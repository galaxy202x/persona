package t3code

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func swap[T any](t *testing.T, target *T, next T) {
	t.Helper()
	prev := *target
	*target = next
	t.Cleanup(func() { *target = prev })
}

func ptr[T any](v T) *T { return &v }

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func refusalOf(t *testing.T, err error) (string, map[string]any) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("not a refusal: %v", err)
	}
	data := map[string]any{}
	_ = json.Unmarshal(re.Data, &data)
	return re.Code, data
}

func sqlite3WithJSON(t *testing.T) string {
	t.Helper()
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("no sqlite3 here (macOS has one): run these on a Mac")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, sqlite, "-json", ":memory:", "SELECT 1 AS n").CombinedOutput()
	if err != nil || !strings.Contains(string(out), `"n"`) {
		t.Skipf("sqlite3 at %s has no -json (SQLite 3.33 or newer; macOS's own has it): %s", sqlite, strings.TrimSpace(string(out)))
	}
	return sqlite
}

func sqliteWrite(t *testing.T, db, sql string) {
	t.Helper()
	if out, err := exec.Command(sqlite3WithJSON(t), "-cmd", ".timeout 5000", db, sql).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-ticker.C:
			if cond() {
				return
			}
		}
	}
}

// bridgeHost drives a real t3codeBridge over an in-process net.Pipe RPC peer without *Node or RuntimeHost.
type bridgeHost struct {
	peer   *rpc.Peer
	bridge *t3codeBridge

	mu        sync.Mutex
	helloCaps map[string]bool
	rows      map[string]proto.Session
	asked     []proto.Interaction
	cancels   []string
	resolve   func(context.Context, proto.Interaction) proto.Resolution
}

func startBridgeHost(t *testing.T, f *fakeT3Code, resolve func(context.Context, proto.Interaction) proto.Resolution) *bridgeHost {
	t.Helper()
	useFakeT3Code(t, f)
	st, ok := t3codeServerOf(t3codeHome())
	if !ok {
		t.Fatal("fake T3 Code server state not found")
	}
	hostEnd, bridgeEnd := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())

	h := &bridgeHost{
		peer:      rpc.New("h", hostEnd),
		helloCaps: map[string]bool{},
		rows:      map[string]proto.Session{},
		resolve:   resolve,
	}
	h.peer.OnRequest = func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "runtime.hello":
			var p struct {
				Caps map[string]bool `json:"caps"`
			}
			_ = json.Unmarshal(params, &p)
			h.mu.Lock()
			h.helloCaps = maps.Clone(p.Caps)
			h.mu.Unlock()
			return map[string]bool{"ok": true}, nil
		case "interaction.create":
			var p struct {
				Interaction proto.Interaction `json:"interaction"`
			}
			_ = json.Unmarshal(params, &p)
			h.mu.Lock()
			h.asked = append(h.asked, p.Interaction)
			fn := h.resolve
			h.mu.Unlock()
			if fn != nil {
				return fn(reqCtx, p.Interaction), nil
			}
			return proto.Resolution{Dismiss: true}, nil
		default:
			return nil, &rpc.Error{Code: "unsupported", Message: "unsupported: " + method}
		}
	}
	h.peer.OnEvent = func(event string, params json.RawMessage) {
		switch event {
		case "runtime.sessions":
			var p struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if json.Unmarshal(params, &p) == nil {
				next := make(map[string]proto.Session, len(p.Sessions))
				for _, s := range p.Sessions {
					next[s.SessionID] = s
				}
				h.mu.Lock()
				h.rows = next
				h.mu.Unlock()
			}
		case "interaction.cancel":
			var p struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(params, &p) == nil && p.ID != "" {
				h.mu.Lock()
				h.cancels = append(h.cancels, p.ID)
				h.mu.Unlock()
			}
		}
	}

	hostDone := make(chan struct{})
	go func() {
		defer close(hostDone)
		_ = h.peer.Serve(ctx, hostEnd)
	}()

	b := newT3CodeBridge(newT3CodeMCP(st.mcpEndpoint, f.token), bridgeEnd, t.Logf)
	h.bridge = b
	b.settings = st.settings
	b.stateDB = st.stateDB
	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		_ = b.run(ctx, st.ServerVersion)
	}()

	t.Cleanup(func() {
		cancel()
		_ = hostEnd.Close()
		_ = bridgeEnd.Close()
		<-bridgeDone
		<-hostDone
	})
	return h
}

func (h *bridgeHost) call(t *testing.T, method string, params any) (json.RawMessage, error) {
	t.Helper()
	var out json.RawMessage
	err := h.peer.Call(context.Background(), method, params, &out)
	return out, err
}

func (h *bridgeHost) sessions() map[string]proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.rows)
}

func (h *bridgeHost) caps() map[string]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.helloCaps)
}

func (h *bridgeHost) askedCards() []proto.Interaction {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.asked)
}

func (h *bridgeHost) cancelIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.cancels)
}

// fakeT3Code is a T3 Code server's MCP endpoint and its t3 command line, as the bridge uses them (synthetic data).
type fakeT3Code struct {
	t     *testing.T
	token string
	srv   *httptest.Server

	mu          sync.Mutex
	initialized bool
	pinged      bool
	interrupts  []string
	archived    []string
	sends       []string // "<thread> <message>"
	starts      []string // "<project> <message>"
	revoked     []string

	threads   []map[string]any            // what t3_thread_list answers (t3codeFakeThreads when nil)
	questions map[string][]string         // thread -> the user-input requests it waits on
	countless map[string]bool             // threads whose read leaves pendingRequestCount out (an older server)
	asked     map[string][]t3codeQuestion // request -> its questions
	responds  []string                    // "<thread> <request> <answers as JSON>"
	listCalls int                         // t3_thread_list calls: one a refresh
	startID   string                      // the thread `t3 thread start` makes ("thr-new" when "")

	// Models (t3codebridge_models.go): what orchestrator_capabilities lists, and the provider and model each start ran
	// with. As T3 Code does, a start that passes none in a project with no default model is refused.
	providers   []map[string]any // t3codeFakeProviders when nil
	defaults    map[string]any   // project id -> its defaultModelSelection (proj-2's codex/gpt-5-mini when nil)
	allDefault  map[string]any   // the default model for all projects, its settings' defaultModelSelection (setAllProjectsDefault)
	startModels []string         // "<project> <instance>/<model>" of each `t3 thread start` and t3_thread_launch
	noCaps      bool             // orchestrator_capabilities is an unknown tool (an older server)
	// Efforts and modes (t3codebridge_modes.go): how each start came and what it ran with, "<how> <instance>/<model>
	// <options> <runtime mode>/<interaction mode>", how being cli (`t3 thread start`), mcp (t3_thread_launch with the
	// bridge's session) or full (with a full-access session); options "id=value,…" or "-".
	launches []string

	// Pictures (t3codebridge_pictures.go): the sign-in for MCP clients, the uploads and the tools that send them.
	clients    map[string]string    // client id -> its name (POST /oauth/mcp/register)
	pairings   []string             // labels of the pairing codes `t3 auth pairing create` made
	approved   map[string][2]string // authorization code -> client id, PKCE challenge
	full       map[string]string    // full-access token -> its session's label, while the session lasts
	fullIDs    map[string]string    // full-access session id -> its token
	pending    map[string]*t3codeFakeUpload
	discarded  []string // attachment ids
	pictured   []string // "<thread> <message> <picture>..." (t3_thread_send_attachments)
	launched   []string // "<project> <title> <message> <picture>..." (t3_thread_launch)
	refuseSend bool     // t3_thread_send_attachments fails (an archived thread)

	// Answers and stops above the bridge's ceiling (t3codebridge_questions.go).
	fullCalls     []string // "<tool> [<action>] <thread>" of each call a full-access session made
	refuseRespond int      // how many more answers T3 Code does not take (a provider that refused the answer)
	noPairing     bool     // `t3 auth pairing create` is not there (a T3 Code without the sign-in for MCP clients)

	// Steer sends through MCP t3_thread_send (t3codebridge_calls.go).
	mcpSends            []string // "<mcp|full> <thread> <mode> <message>"
	threadSendHandler   func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool
	threadLaunchHandler func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool
	pictureStatus       string // status answered by t3_thread_send_attachments ("starting" when "")

	// Titles (t3codebridge_titles.go).
	namesNot bool              // t3_thread_launch takes no generateTitle and `t3 thread start` no --generate-title (T3 Code 0.1.11)
	titles   []string          // "<cli|mcp|full> <title> [generate]" of each start, the title it was launched with
	updates  []string          // "<mcp|full> <thread> <action> [<title>]" of each t3_thread_update
	started  map[string]string // thread -> the runtime mode it was launched in, for threads not listed yet

	// Linked worktrees (t3codebridge_worktree.go).
	projects            []map[string]any // what t3_project_list answers (default demo projects when nil)
	noWorkspaceStrategy bool             // t3_thread_launch omits workspaceStrategy (an older T3 Code server)
	workspaceStrategies []string         // "<how> <project> <type> <worktreePath>" of each t3_thread_launch with workspaceStrategy

	// Queued messages (t3codebridge_queue.go): each thread's queue in T3 Code's send order, and the cancels, sends and
	// interrupts in the order T3 Code got them ("cancel <how> <thread> <run>", "send <thread> <text>",
	// "interrupt <thread> stop|turn").
	queue          map[string][]t3codeFakeQueued
	queueOps       []string
	failCancelRun  string // if set, t3_queue cancel for this run fails with a non-"not queued" tool error
	failSendSubstr string // if set, `t3 thread send` whose stdin contains this fails
}

// t3codeFakeLaunched is the thread t3_thread_launch makes: T3 Code names one launched for an MCP caller "mcp:" and a
// UUID.
const t3codeFakeLaunched = "mcp:1b4e28ba-2fa1-41d2-883f-0016d3cca427"

// t3codeFakeUpload is an upload t3_attachment_prepare_upload announced and the bytes POSTed for it.
type t3codeFakeUpload struct {
	name, mime string
	size       int
	data       []byte
	posted     bool
}

// t3codeFakeProviders are the provider instances a fake T3 Code lists unless a test gives its own: Codex, Claude (one
// of its models left out of the short list), a second Claude instance of its own name, and a disabled Antigravity.
func t3codeFakeProviders() []map[string]any {
	models := func(ids ...string) []map[string]any {
		out := []map[string]any{}
		for _, id := range ids {
			out = append(out, t3codeFakeModel(id))
		}
		return out
	}
	return []map[string]any{
		{"providerInstanceId": "codex", "driverKind": "codex", "displayName": "Codex", "models": models("gpt-5", "gpt-5-mini"), "constraints": []string{}},
		{"providerInstanceId": "claudeAgent", "driverKind": "claudeAgent", "displayName": "Claude",
			"models": models("claude-sonnet", "claude-opus"), "omittedModels": 1, "constraints": []string{}},
		{"providerInstanceId": "claude-relay", "driverKind": "claudeAgent", "displayName": "Claude · Relay", "models": models("claude-opus"),
			"constraints": []string{}, "runtimeModes": []string{"approval-required", "full-access"}},
		{"providerInstanceId": "antigravity", "driverKind": "antigravity", "displayName": "Antigravity", "models": models("gemini-pro"),
			"constraints": []string{"Provider instance is disabled."}},
	}
}

// t3codeFakeOmitted are the models orchestrator_capabilities leaves out of its short list, found by search.
var t3codeFakeOmitted = map[string][]string{"claudeAgent": {"claude-haiku"}}

// t3codeFakeModel is model id as orchestrator_capabilities lists it, with the thinking option T3 Code gives it (as T3
// Code 0.1.11 lists its models: Claude's effort, Codex's reasoningEffort; a model with no thinking option has none).
func t3codeFakeModel(id string) map[string]any {
	opts := map[string][]any{
		"claude-sonnet": {map[string]any{"id": "effort", "values": []any{"low", "medium", "high", "xhigh", "max", "ultrathink"}, "default": "medium"},
			map[string]any{"id": "fastMode", "values": []any{false, true}}},
		"claude-opus":  {map[string]any{"id": "effort", "values": []any{"default", "low", "medium", "high"}, "default": "default"}},
		"claude-haiku": {map[string]any{"id": "effort", "values": []any{"low", "medium", "high"}, "default": "medium"}},
		"gpt-5": {map[string]any{"id": "reasoningEffort", "values": []any{"low", "medium", "high", "xhigh", "max", "ultra"}, "default": "low"},
			map[string]any{"id": "serviceTier", "values": []any{"default", "priority"}, "default": "default"}},
	}[id]
	if opts == nil {
		return map[string]any{"id": id}
	}
	return map[string]any{"id": id, "options": opts}
}

// t3codeModeRank is how much a T3 Code runtime mode allows, narrowest first; -1 for none.
func t3codeModeRank(mode string) int { return slices.Index(t3codeRuntimeModes, mode) }

// capabilities answers orchestrator_capabilities: the short list, or with search the models matching it.
func (f *fakeT3Code) capabilities(w http.ResponseWriter, id json.RawMessage, args map[string]any) {
	f.mu.Lock()
	providers, noCaps := f.providers, f.noCaps
	f.mu.Unlock()
	if noCaps {
		writeT3Failure(w, id, "invalid_request", "unknown tool")
		return
	}
	if providers == nil {
		providers = t3codeFakeProviders()
	}
	if search, _ := args["search"].(string); search != "" {
		var out []map[string]any
		for _, p := range providers {
			q := maps.Clone(p)
			var found []map[string]any
			ids := append([]string{}, t3codeFakeOmitted[fmt.Sprint(p["providerInstanceId"])]...)
			for _, m := range p["models"].([]map[string]any) {
				ids = append(ids, fmt.Sprint(m["id"]))
			}
			for _, mid := range ids {
				if strings.Contains(mid, search) {
					found = append(found, t3codeFakeModel(mid))
				}
			}
			q["models"], q["omittedModels"] = found, 0
			out = append(out, q)
		}
		providers = out
	}
	writeT3Tool(w, id, map[string]any{"parentThreadId": nil, "runtimeMode": "approval-required", "interactionMode": "default",
		"providers": providers})
}

// defaultOf is project's defaultModelSelection (nil: none). f.mu held.
func (f *fakeT3Code) defaultOf(project string) any {
	if f.defaults == nil {
		if project == "proj-2" {
			return map[string]any{"instanceId": "codex", "model": "gpt-5-mini"}
		}
		return nil
	}
	return f.defaults[project]
}

// startModel is the provider and model a start in project runs with, as T3 Code's t3_thread_launch resolves them: the
// ones passed, else its default model for the project (the project's own, else the one for all projects) with that
// default's options ("id=value"); an error with T3 Code's words when neither is there or the provider does not offer
// the model. f.mu held.
func (f *fakeT3Code) startModel(project, instance, model string) (string, []string, error) {
	var opts []string
	if instance == "" {
		def, _ := f.defaultOf(project).(map[string]any)
		if def == nil {
			def = f.allDefault
		}
		if def == nil {
			return "", nil, errors.New("Pass modelSelection: the project has no default model. orchestrator_capabilities lists providers and models.")
		}
		instance, model = fmt.Sprint(def["instanceId"]), fmt.Sprint(def["model"])
		list, _ := def["options"].([]map[string]any)
		for _, o := range list {
			opts = append(opts, fmt.Sprintf("%v=%v", o["id"], o["value"]))
		}
	}
	providers := f.providers
	if providers == nil {
		providers = t3codeFakeProviders()
	}
	for _, p := range providers {
		if p["providerInstanceId"] != instance {
			continue
		}
		ids := append([]string{}, t3codeFakeOmitted[instance]...)
		for _, m := range p["models"].([]map[string]any) {
			ids = append(ids, fmt.Sprint(m["id"]))
		}
		if !slices.Contains(ids, model) {
			return "", nil, fmt.Errorf("Model %s is not advertised by provider %s.", model, instance)
		}
	}
	f.startModels = append(f.startModels, project+" "+instance+"/"+model)
	return instance + "/" + model, opts, nil
}

// setAllProjectsDefault sets T3 Code's default model for all projects to sel, as Settings › Threads › New threads ›
// Model does: in f, and in the settings file beside the server's state in the T3 home useFakeT3Code made.
func (f *fakeT3Code) setAllProjectsDefault(t *testing.T, sel map[string]any) {
	t.Helper()
	f.mu.Lock()
	f.allDefault = sel
	f.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"defaultModelSelection": sel, "projectSettingsFolded": true})
	if err := os.WriteFile(filepath.Join(t3codeHome(), "userdata", "settings.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// runtimeModesOf are the runtime modes provider instance runs (none listed: all). f.mu held.
func (f *fakeT3Code) runtimeModesOf(instance string) []string {
	providers := f.providers
	if providers == nil {
		providers = t3codeFakeProviders()
	}
	for _, p := range providers {
		if p["providerInstanceId"] == instance {
			modes, _ := p["runtimeModes"].([]string)
			return modes
		}
	}
	return nil
}

// t3codeFakeThreads are the threads a fake T3 Code lists unless a test gives its own.
func t3codeFakeThreads() []map[string]any {
	return []map[string]any{
		{"threadId": "thr-1", "projectId": "proj-1", "title": "Tidy the build", "status": "running",
			"providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 5, "updatedAt": "2026-11-20T10:00:00.000Z"},
		{"threadId": "thr-2", "projectId": "proj-2", "title": "", "status": "waiting",
			"providerInstanceId": "codex", "model": "gpt-5", "runtimeMode": "approval-required",
			"interactionMode": "plan", "itemCount": 0, "updatedAt": "2026-11-20T09:00:00.000Z"},
	}
}

func newFakeT3Code(t *testing.T) *fakeT3Code {
	f := &fakeT3Code{t: t, token: "synthetic-t3-token", questions: map[string][]string{},
		countless: map[string]bool{"thr-2": true}, asked: map[string][]t3codeQuestion{},
		clients: map[string]string{}, approved: map[string][2]string{}, full: map[string]string{}, fullIDs: map[string]string{},
		pending: map[string]*t3codeFakeUpload{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeT3Code) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		f.serveSignInAndUploads(w, r)
		return
	}
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	_, fullAccess := f.full[auth]
	f.mu.Unlock()
	if auth != f.token && !fullAccess {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Header.Get("Origin") != "" {
		w.WriteHeader(http.StatusForbidden) // T3 Code refuses browser origins
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusOK)
		return
	}
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
		Result json.RawMessage `json:"result"`
	}
	_ = json.NewDecoder(r.Body).Decode(&msg)
	switch {
	case msg.Method == "" && len(msg.Result) > 0: // the client's answer to the ping
		f.mu.Lock()
		f.pinged = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		return
	case msg.Method == "initialize":
		w.Header().Set("Mcp-Session-Id", "mcp-session-1")
		writeT3Result(w, msg.ID, map[string]any{"protocolVersion": t3codeMCPProtocol, "capabilities": map[string]any{}})
		return
	case msg.Method == "notifications/initialized":
		f.mu.Lock()
		f.initialized = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		return
	case r.Header.Get("Mcp-Session-Id") != "mcp-session-1":
		w.WriteHeader(http.StatusBadRequest)
		return
	case msg.Method == "tools/list":
		f.toolList(w, msg.ID)
		return
	}
	args := msg.Params.Arguments
	if fullAccess && msg.Params.Name != "" {
		f.mu.Lock()
		f.fullCalls = append(f.fullCalls, strings.Join(slices.DeleteFunc([]string{msg.Params.Name, fmt.Sprint(args["action"]),
			fmt.Sprint(args["threadId"])}, func(s string) bool { return s == "<nil>" }), " "))
		f.mu.Unlock()
	}
	switch msg.Params.Name {
	case "t3_project_list":
		f.mu.Lock()
		var projects []map[string]any
		if f.projects != nil {
			projects = make([]map[string]any, len(f.projects))
			for i, p := range f.projects {
				projects[i] = maps.Clone(p)
				if _, has := projects[i]["defaultModelSelection"]; !has {
					projects[i]["defaultModelSelection"] = f.defaultOf(fmt.Sprint(p["id"]))
				}
			}
		} else {
			projects = []map[string]any{
				{"id": "proj-1", "title": "Demo App", "workspaceRoot": "/code/demo", "defaultModelSelection": f.defaultOf("proj-1")},
				{"id": "proj-2", "title": "Demo App Docs", "workspaceRoot": "/code/demo/docs", "defaultModelSelection": f.defaultOf("proj-2")},
			}
		}
		f.mu.Unlock()
		writeT3Tool(w, msg.ID, map[string]any{"projects": projects, "nextCursor": nil})
	case "orchestrator_capabilities":
		f.capabilities(w, msg.ID, args)
	case "t3_thread_list":
		f.mu.Lock()
		src := f.threads
		f.listCalls++
		var threads []map[string]any
		if src != nil {
			threads = make([]map[string]any, len(src))
			for i, th := range src {
				threads[i] = maps.Clone(th)
			}
		}
		f.mu.Unlock()
		if threads == nil {
			threads = t3codeFakeThreads()
		}
		writeT3Tool(w, msg.ID, map[string]any{"threads": threads, "nextCursor": nil, "total": len(threads)})
	case "t3_thread_read":
		f.read(w, msg.ID, args)
	case "t3_pending_request":
		f.pendingRequest(w, msg.ID, args, fullAccess)
	case "t3_thread_send":
		f.threadSend(w, msg.ID, args, fullAccess)
	case "t3_thread_interrupt":
		tid, _ := args["threadId"].(string)
		if tid == "thr-1" && !fullAccess { // full access, above a CLI-issued session's ceiling
			writeT3Failure(w, msg.ID, "runtime_mode_escalation_denied", "This session's access is approval-required.")
			return
		}
		stop, _ := args["stop"].(bool)
		f.mu.Lock()
		f.interrupts = append(f.interrupts, tid)
		f.queueOps = append(f.queueOps, "interrupt "+tid+" "+map[bool]string{true: "stop", false: "turn"}[stop])
		active := t3codeFakeActive(f.statusLocked(tid))
		f.mu.Unlock()
		if !stop && !active { // T3 Code interrupts the newest running turn, and none runs
			writeT3Tool(w, msg.ID, map[string]any{"threadId": tid, "runId": nil, "status": "no_active_run"})
			return
		}
		writeT3Tool(w, msg.ID, map[string]any{"threadId": tid, "runId": "run-2", "status": "interrupt_requested"})
	case "t3_queue":
		f.queueTool(w, msg.ID, args, fullAccess)
	case "t3_thread_organize":
		tid, _ := args["threadId"].(string)
		f.mu.Lock()
		threads := f.threads
		if threads == nil {
			threads = t3codeFakeThreads()
		}
		mode := f.started[tid]
		if i := slices.IndexFunc(threads, func(th map[string]any) bool { return th["threadId"] == tid }); i >= 0 {
			mode = fmt.Sprint(threads[i]["runtimeMode"])
		}
		if mode != "" && !fullAccess && !t3codeWithinCeiling(mode) { // as T3 Code 0.1.11: not above the caller's ceiling
			f.mu.Unlock()
			writeT3Failure(w, msg.ID, "runtime_mode_escalation_denied", "Thread "+tid+" runs in "+mode+"/default, above this caller's approval-required/default limit.")
			return
		}
		f.archived = append(f.archived, fmt.Sprint(tid, " ", args["action"]))
		f.mu.Unlock()
		writeT3Tool(w, msg.ID, map[string]any{"sequence": 1})
	case "t3_attachment_prepare_upload", "t3_attachment_discard", "t3_thread_send_attachments", "t3_thread_launch":
		f.pictureTool(w, msg.ID, msg.Params.Name, args, fullAccess)
	case "t3_thread_update":
		f.threadUpdate(w, msg.ID, args, fullAccess)
	default:
		writeT3Failure(w, msg.ID, "invalid_request", "unknown tool")
	}
}

// serveSignInAndUploads answers T3 Code's sign-in for MCP clients (register, approval with a pairing code, the token
// for its code, PKCE checked) and the uploads of pictures to the addresses t3_attachment_prepare_upload gave.
func (f *fakeT3Code) serveSignInAndUploads(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	resource := f.srv.URL + "/mcp"
	f.mu.Lock()
	defer f.mu.Unlock()
	switch path := r.URL.Path; {
	case path == "/oauth/mcp/register":
		var in struct {
			Name      string   `json:"client_name"`
			Redirects []string `json:"redirect_uris"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		id := fmt.Sprintf("client-%d", len(f.clients)+1)
		f.clients[id] = in.Name
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": id, "client_name": in.Name, "redirect_uris": in.Redirects,
			"grant_types": []string{"authorization_code"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none"})
	case path == "/oauth/mcp/decision":
		var in struct {
			Authorization map[string]string `json:"authorization"`
			Decision      map[string]string `json:"decision"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		a, d := in.Authorization, in.Decision
		if f.clients[a["client_id"]] == "" || a["response_type"] != "code" || a["code_challenge_method"] != "S256" ||
			a["code_challenge"] == "" || a["resource"] != resource || d["_tag"] != "pairing-code" || d["access"] != "full-access" ||
			d["code"] != "PAIRCODE2345" || len(f.pairings) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"_tag": "AuthMcpApprovalError", "message": "Not approved."})
			return
		}
		code := fmt.Sprintf("code-%d", len(f.approved)+1)
		f.approved[code] = [2]string{a["client_id"], a["code_challenge"]}
		writeJSON(w, map[string]any{"redirectTo": a["redirect_uri"] + "?code=" + code + "&state=" + a["state"] + "&iss=x"})
	case path == "/oauth/mcp/token":
		_ = r.ParseForm()
		got, ok := f.approved[r.PostForm.Get("code")]
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || got[0] != r.PostForm.Get("client_id") || got[1] != base64.RawURLEncoding.EncodeToString(sum[:]) ||
			r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("resource") != resource {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant", "error_description": "The code is invalid."})
			return
		}
		delete(f.approved, r.PostForm.Get("code"))
		token := fmt.Sprintf("synthetic-full-token-%d", len(f.fullIDs)+1)
		f.full[token] = f.clients[got[0]]
		f.fullIDs[fmt.Sprintf("sess-full-%d", len(f.fullIDs)+1)] = token
		writeJSON(w, map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": 2592000,
			"scope": "orchestration:read orchestration:operate"})
	case strings.HasPrefix(path, "/api/attachments/upload/"):
		up := f.pending[strings.TrimPrefix(path, "/api/attachments/upload/")]
		data, _ := io.ReadAll(r.Body)
		if up == nil || up.posted || len(data) != up.size || r.Header.Get("Content-Type") != up.mime {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		up.data, up.posted = data, true
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// pictureTool answers T3 Code's attachment tools and t3_thread_launch. Sending to a full-access thread, and launching
// one (T3 Code's default mode), needs a full-access session, as T3 Code holds the caller's mode ceiling.
func (f *fakeT3Code) pictureTool(w http.ResponseWriter, id json.RawMessage, tool string, args map[string]any, fullAccess bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	attached := func() ([]string, bool) {
		list, _ := args["attachments"].([]any)
		var out []string
		for _, raw := range list {
			a, _ := raw.(map[string]any)
			up := f.pending[fmt.Sprint(a["id"])]
			if up == nil || !up.posted || a["type"] != "image" || a["name"] != up.name || a["mimeType"] != up.mime ||
				a["sizeBytes"] != float64(up.size) {
				return nil, false
			}
			out = append(out, up.name+":"+string(up.data))
		}
		return out, len(out) > 0
	}
	switch tool {
	case "t3_attachment_prepare_upload":
		up, _ := args["upload"].(map[string]any)
		size, _ := up["sizeBytes"].(float64)
		aid := fmt.Sprintf("pending-%d", len(f.pending)+1)
		f.pending[aid] = &t3codeFakeUpload{name: fmt.Sprint(up["name"]), mime: fmt.Sprint(up["mimeType"]), size: int(size)}
		writeT3Tool(w, id, map[string]any{"attachmentId": aid, "relativeUrl": "/api/attachments/upload/" + aid,
			"expiresAt": 1, "uploadUrl": "http://elsewhere.example/api/attachments/upload/" + aid})
	case "t3_attachment_discard":
		f.discarded = append(f.discarded, fmt.Sprint(args["attachmentId"]))
		writeT3Tool(w, id, map[string]any{})
	case "t3_thread_send_attachments":
		tid, _ := args["threadId"].(string)
		pics, ok := attached()
		switch {
		case tid == "thr-1" && !fullAccess:
			writeT3Failure(w, id, "runtime_mode_escalation_denied", "Thread thr-1 runs in full-access/default, above this caller's approval-required/default limit.")
		case !ok:
			writeT3Failure(w, id, "invalid_request", "Attachments must be pending uploads or already belong to the target thread.")
		case f.refuseSend:
			writeT3Failure(w, id, "invalid_request", "Unarchive the target thread before sending attachments.")
		default:
			msg, _ := args["message"].(string)
			f.pictured = append(f.pictured, strings.Join(append([]string{tid, msg}, pics...), " "))
			writeT3Tool(w, id, map[string]any{"threadId": tid, "messageId": "msg-1", "runId": "run-3", "status": cmp.Or(f.pictureStatus, "starting")})
		}
	case "t3_thread_launch":
		if h := f.threadLaunchHandler; h != nil && h(w, id, args, fullAccess) {
			return
		}
		// As T3 Code: a thread starts in the mode asked, else the project's default (full access) held to the caller's
		// ceiling; a mode above that ceiling is refused, as is one the provider does not run.
		var pics []string
		if _, any := args["attachments"]; any {
			var ok bool
			if pics, ok = attached(); !ok {
				writeT3Failure(w, id, "invalid_request", "Attachments must be pending uploads.")
				return
			}
		}
		ceiling, how := "approval-required", "mcp"
		if fullAccess {
			ceiling, how = "full-access", "full"
		}
		mode, _ := args["runtimeMode"].(string)
		if mode != "" && t3codeModeRank(mode) > t3codeModeRank(ceiling) {
			writeT3Failure(w, id, "runtime_mode_escalation_denied", "Child runtime mode "+mode+" is broader than parent mode "+ceiling+".")
			return
		}
		sel, _ := args["modelSelection"].(map[string]any)
		instance, model := "", ""
		if sel != nil {
			instance, model = fmt.Sprint(sel["instanceId"]), fmt.Sprint(sel["model"])
		}
		ran, defOpts, err := f.startModel(fmt.Sprint(args["projectId"]), instance, model)
		if err != nil {
			writeT3Failure(w, id, "invalid_request", err.Error())
			return
		}
		if mode == "" {
			mode = ceiling
		} else if runs := f.runtimeModesOf(strings.Split(ran, "/")[0]); len(runs) > 0 && !slices.Contains(runs, mode) {
			writeT3Failure(w, id, "invalid_request", "Provider does not offer runtime mode "+mode+".")
			return
		}
		interaction, _ := args["interactionMode"].(string)
		interaction = cmp.Or(interaction, "default")
		opts := defOpts
		if sel != nil {
			list, _ := sel["options"].([]any)
			for _, raw := range list {
				o, _ := raw.(map[string]any)
				opts = append(opts, fmt.Sprintf("%v=%v", o["id"], o["value"]))
			}
		}
		f.launches = append(f.launches, how+" "+ran+" "+cmp.Or(strings.Join(opts, ","), "-")+" "+mode+"/"+interaction)
		if _, takes := args["generateTitle"]; takes && f.namesNot {
			writeT3Failure(w, id, "invalid_request", "Unknown argument generateTitle.")
			return
		}
		if wsRaw, hasWS := args["workspaceStrategy"]; hasWS {
			if f.noWorkspaceStrategy {
				writeT3Failure(w, id, "invalid_request", "Unknown argument workspaceStrategy.")
				return
			}
			ws, _ := wsRaw.(map[string]any)
			f.workspaceStrategies = append(f.workspaceStrategies, strings.Join([]string{
				how, fmt.Sprint(args["projectId"]), fmt.Sprint(ws["type"]), fmt.Sprint(ws["worktreePath"]),
			}, " "))
		}
		f.titles = append(f.titles, strings.Join(slices.DeleteFunc([]string{how, fmt.Sprint(args["title"]),
			map[bool]string{true: "generate"}[args["generateTitle"] == true]}, func(s string) bool { return s == "" }), " "))
		f.launchedIn(t3codeFakeLaunched, mode)
		msg, _ := args["message"].(string)
		f.launched = append(f.launched, strings.Join(append([]string{fmt.Sprint(args["projectId"]), fmt.Sprint(args["title"]), msg}, pics...), " "))
		writeT3Tool(w, id, map[string]any{"threadId": t3codeFakeLaunched, "projectId": args["projectId"], "runId": "run-10", "status": "starting",
			"modelSelection": map[string]any{"instanceId": "codex", "model": "gpt-5"}})
	}
}

// read answers t3_thread_read as an event stream, with a ping before the answer.
func (f *fakeT3Code) read(w http.ResponseWriter, id json.RawMessage, args map[string]any) {
	text := func(s string) *string { return &s }
	all := []map[string]any{
		{"position": 0, "itemId": "i0", "type": "user_message", "status": "completed", "text": text("Tidy the build please"), "updatedAt": "2026-11-20T09:59:00.000Z"},
		{"position": 1, "itemId": "i1", "type": "reasoning", "status": "completed", "text": text("Looking at the Makefile"), "updatedAt": "2026-11-20T09:59:01.000Z"},
		{"position": 2, "itemId": "i2", "type": "command_execution", "status": "completed", "title": text("make lint"), "text": text("ok"), "updatedAt": "2026-11-20T09:59:02.000Z"},
		{"position": 3, "itemId": "i3", "type": "checkpoint", "status": "completed", "updatedAt": "2026-11-20T09:59:03.000Z"},
		{"position": 4, "itemId": "i4", "type": "assistant_message", "status": "completed", "text": text("The build "), "textTruncated": true, "nextTextOffset": 10, "updatedAt": "2026-11-20T09:59:04.000Z"},
	}
	// Large items can fill a page before the requested limit. T3 defaults to the newest page.
	limit := min(2, int(args["limit"].(float64)))
	end := len(all)
	if v, ok := args["beforePosition"].(float64); ok {
		end = int(v)
	}
	start := max(0, end-limit)
	if v, ok := args["afterPosition"].(float64); ok {
		start = int(v) + 1
		end = min(len(all), start+limit)
	}
	page := all[start:end]
	if args["itemId"] == "i4" && args["textOffset"] == float64(10) {
		page = []map[string]any{{"position": 4, "itemId": "i4", "type": "assistant_message", "text": "is tidy."}}
	}
	var next any
	if len(page) > 0 {
		next = page[len(page)-1]["position"]
	}
	tid, _ := args["threadId"].(string)
	thread := map[string]any{"threadId": tid, "itemCount": len(all), "activeRunId": nil}
	f.mu.Lock()
	if status := f.statusLocked(tid); t3codeFakeActive(status) {
		thread["activeRunId"], thread["status"] = "run-active", status
	}
	if !f.countless[tid] {
		thread["pendingRequestCount"] = len(f.questions[tid])
	}
	f.mu.Unlock()
	res := map[string]any{"thread": thread,
		"recentRuns": []any{}, "items": page, "nextPosition": next,
		"hasMore": len(page) > 0 && page[len(page)-1]["position"].(int) < len(all)-1}
	raw, _ := json.Marshal(res)
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"srv-1\",\"method\":\"ping\"}\n\n")
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(raw)}}, "structuredContent": json.RawMessage(raw)}})
	_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", body)
}

// pendingRequest answers t3_pending_request as T3 Code does: it lists and reads a thread's questions for any session,
// and takes an answer in the full-access thread thr-1 only from a full-access session, not from one held to
// approval-required.
func (f *fakeT3Code) pendingRequest(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) {
	tid, _ := args["threadId"].(string)
	req, _ := args["requestId"].(string)
	f.mu.Lock()
	defer f.mu.Unlock()
	waiting := slices.Contains(f.questions[tid], req)
	switch args["action"] {
	case "list":
		writeT3Tool(w, id, map[string]any{"requestIds": append([]string{}, f.questions[tid]...)})
	case "read":
		if !waiting {
			writeT3Failure(w, id, "invalid_request", "The pending user-input request was not found.")
			return
		}
		writeT3Tool(w, id, map[string]any{"requestId": req, "questions": f.asked[req]})
	case "respond":
		if tid == "thr-1" && !fullAccess { // full access, above the session's ceiling
			writeT3Failure(w, id, "runtime_mode_escalation_denied", "This session's access is approval-required.")
			return
		}
		if !waiting {
			writeT3Failure(w, id, "invalid_request", "The user-input request was already answered.")
			return
		}
		if f.refuseRespond > 0 {
			f.refuseRespond--
			writeT3Failure(w, id, "invalid_request", "The provider did not take the answer.")
			return
		}
		raw, _ := json.Marshal(args["answers"])
		f.responds = append(f.responds, tid+" "+req+" "+string(raw))
		f.questions[tid] = slices.DeleteFunc(f.questions[tid], func(s string) bool { return s == req })
		writeT3Tool(w, id, map[string]any{"sequence": 7})
	default:
		writeT3Failure(w, id, "invalid_request", "unknown action")
	}
}

// threadSend answers MCP t3_thread_send as T3 Code 0.1.14 does: checks the caller's mode ceiling against the thread's
// runtimeMode, steers a live thread when mode is "steer", and refuses with thread_not_sendable when no turn is running.
func (f *fakeT3Code) threadSend(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) {
	f.mu.Lock()
	override := f.threadSendHandler
	f.mu.Unlock()
	if override != nil && override(w, id, args, fullAccess) {
		return
	}
	tid, _ := args["threadId"].(string)
	msg, _ := args["message"].(string)
	mode, _ := args["mode"].(string)
	f.mu.Lock()
	threads := f.threads
	if threads == nil {
		threads = t3codeFakeThreads()
	}
	var target map[string]any
	for _, th := range threads {
		if th["threadId"] == tid {
			target = th
			break
		}
	}
	if target == nil {
		f.mu.Unlock()
		writeT3Failure(w, id, "thread_not_found", "The thread was not found.")
		return
	}
	runtimeMode, _ := target["runtimeMode"].(string)
	status, _ := target["status"].(string)
	if runtimeMode != "approval-required" && !fullAccess {
		f.mu.Unlock()
		writeT3Failure(w, id, "runtime_mode_escalation_denied",
			fmt.Sprintf("Thread %q runs in %s/default, above this caller's approval-required/default limit.", tid, runtimeMode))
		return
	}
	how := "mcp"
	if fullAccess {
		how = "full"
	}
	f.mcpSends = append(f.mcpSends, how+" "+tid+" "+mode+" "+msg)
	f.mu.Unlock()
	if mode == "steer" && !t3codeLive(status) {
		writeT3Failure(w, id, "thread_not_sendable",
			fmt.Sprintf("Thread %s has no running turn that can be steered. Send with mode: \"auto\" or \"queue\" to start a new turn there.", tid))
		return
	}
	delivery := "started"
	runStatus := "starting"
	if t3codeLive(status) {
		if mode == "steer" {
			delivery, runStatus = "steered", "running"
		} else {
			delivery, runStatus = "queued", "queued"
		}
	}
	writeT3Tool(w, id, map[string]any{"threadId": tid, "messageId": "msg-steer-1", "runId": "run-1", "status": runStatus, "delivery": delivery})
}

func writeT3Result(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func writeT3Tool(w http.ResponseWriter, id json.RawMessage, structured any) {
	raw, _ := json.Marshal(structured)
	writeT3Result(w, id, map[string]any{"content": []map[string]any{{"type": "text", "text": string(raw)}}, "structuredContent": structured})
}

func writeT3Failure(w http.ResponseWriter, id json.RawMessage, code, message string) {
	raw, _ := json.Marshal(map[string]any{"_tag": "OrchestratorMcpFailure", "code": code, "message": message})
	writeT3Result(w, id, map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": string(raw)}}})
}

// toolList answers tools/list: the tools the bridge reads the arguments of, t3_thread_launch's with generateTitle unless
// the server is older (namesNot), and workspaceStrategy unless noWorkspaceStrategy is set.
func (f *fakeT3Code) toolList(w http.ResponseWriter, id json.RawMessage) {
	f.mu.Lock()
	names := !f.namesNot
	workspace := !f.noWorkspaceStrategy
	f.mu.Unlock()
	launch := map[string]any{"projectId": map[string]any{"type": "string"}, "title": map[string]any{"type": "string"},
		"message": map[string]any{"type": "string"}}
	if names {
		launch["generateTitle"] = map[string]any{"type": "boolean"}
	}
	if workspace {
		launch["workspaceStrategy"] = map[string]any{"type": "object"}
	}
	writeT3Result(w, id, map[string]any{"tools": []map[string]any{
		{"name": "t3_thread_list", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
		{"name": "t3_thread_launch", "inputSchema": map[string]any{"type": "object", "properties": launch, "required": []string{"title"}}},
	}})
}

// threadUpdate answers t3_thread_update as T3 Code: held to the caller's mode ceiling, a rename takes the title given
// and regenerate_title names the thread from its first message.
func (f *fakeT3Code) threadUpdate(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tid, _ := args["threadId"].(string)
	action, _ := args["action"].(string)
	title, _ := args["title"].(string)
	if f.threads == nil {
		f.threads = t3codeFakeThreads()
	}
	i := slices.IndexFunc(f.threads, func(th map[string]any) bool { return th["threadId"] == tid })
	if i < 0 {
		mode, ok := f.started[tid]
		if !ok {
			writeT3Failure(w, id, "thread_not_found", "No thread "+tid+".")
			return
		}
		f.threads = append(f.threads, map[string]any{"threadId": tid, "projectId": "proj-1", "status": "running",
			"runtimeMode": mode, "interactionMode": "default", "itemCount": 1, "updatedAt": "2026-11-20T11:00:00.000Z"})
		i = len(f.threads) - 1
	}
	if mode := fmt.Sprint(f.threads[i]["runtimeMode"]); !fullAccess && !t3codeWithinCeiling(mode) {
		writeT3Failure(w, id, "runtime_mode_escalation_denied", "Thread runs in "+mode+"/default, above this caller's approval-required/default limit.")
		return
	}
	how := map[bool]string{true: "full", false: "mcp"}[fullAccess]
	switch action {
	case "rename":
		f.updates = append(f.updates, strings.Join([]string{how, tid, action, title}, " "))
		f.threads[i]["title"] = title
	case "regenerate_title":
		f.updates = append(f.updates, strings.Join([]string{how, tid, action}, " "))
		f.threads[i]["title"] = "Generated title"
	default:
		writeT3Failure(w, id, "invalid_request", "Unknown action.")
		return
	}
	f.threads[i]["updatedAt"] = "2026-11-20T12:00:00.000Z"
	writeT3Tool(w, id, map[string]any{"threadId": tid, "action": action, "title": f.threads[i]["title"], "sequence": 1})
}

// launchedIn notes the runtime mode the thread threadID was launched in. f.mu held.
func (f *fakeT3Code) launchedIn(threadID, mode string) {
	if f.started == nil {
		f.started = map[string]string{}
	}
	f.started[threadID] = mode
}

// cli stands in for the t3 command line.
func (f *fakeT3Code) cli(_ context.Context, stdin string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	joined := strings.Join(args, " ")
	switch {
	case strings.HasPrefix(joined, "auth session issue "):
		if !strings.Contains(joined, "--subject mcp-client") || !strings.Contains(joined, "--json") {
			return nil, errors.New("t3 auth: unexpected flags " + joined)
		}
		return json.Marshal(map[string]any{"sessionId": "sess-1", "token": f.token, "expiresAt": "2026-11-28T00:00:00.000Z"})
	case strings.HasPrefix(joined, "auth session revoke "):
		sid := args[len(args)-1]
		f.revoked = append(f.revoked, sid)
		delete(f.full, f.fullIDs[sid])
		return []byte("{}"), nil
	case joined == "auth session list --json":
		list := []map[string]any{{"sessionId": "sess-1", "client": map[string]any{"label": "Persona"}}}
		for _, sid := range slices.Sorted(maps.Keys(f.fullIDs)) {
			if label, ok := f.full[f.fullIDs[sid]]; ok {
				list = append(list, map[string]any{"sessionId": sid, "client": map[string]any{"label": label}})
			}
		}
		return json.Marshal(list)
	case strings.HasPrefix(joined, "auth pairing create ") && f.noPairing:
		return nil, errors.New("t3 auth: unknown command pairing")
	case strings.HasPrefix(joined, "auth pairing create "):
		label, ok := strings.CutPrefix(joined[strings.Index(joined, "--label "):], "--label ")
		label = strings.TrimSuffix(label, " --json")
		// A code approves a session only at an access its scopes cover: full access needs these four.
		fullAccess := "--scope orchestration:read --scope orchestration:operate --scope settings:write --scope source-control:write "
		if !ok || !strings.HasSuffix(joined, " --json") || !strings.Contains(joined, "--ttl 2m") || !strings.Contains(joined, fullAccess) {
			return nil, errors.New("t3 auth: unexpected flags " + joined)
		}
		f.pairings = append(f.pairings, label)
		return json.Marshal(map[string]any{"id": "pair-1", "credential": "PAIRCODE2345", "label": label})
	case strings.HasPrefix(joined, "thread send --json "):
		if f.failSendSubstr != "" && strings.Contains(stdin, f.failSendSubstr) {
			return nil, errors.New("t3 thread send: transient connection error")
		}
		f.sends = append(f.sends, args[3]+" "+stdin)
		f.queueOps = append(f.queueOps, "send "+args[3]+" "+stdin)
		// A busy thread (a running turn, one waiting on a question among them) gets the message as its next turn.
		threads, delivery := f.threads, "started"
		if threads == nil {
			threads = t3codeFakeThreads()
		}
		if i := slices.IndexFunc(threads, func(th map[string]any) bool { return th["threadId"] == args[3] }); i >= 0 &&
			t3codeLive(fmt.Sprint(threads[i]["status"])) {
			delivery = "queued"
		}
		return json.Marshal(map[string]any{"threadId": args[3], "status": delivery, "delivery": delivery})
	case strings.HasPrefix(joined, "thread start --json "):
		// t3 thread start --json --title=<title> [--generate-title] [--provider <instance> --model <model>
		// [--option <id>=<value>]...] <project> -
		rest, flags, opts, generate := args[3:], map[string]string{}, []string{}, false
		for len(rest) > 2 && strings.HasPrefix(rest[0], "--") {
			if v, ok := strings.CutPrefix(rest[0], "--title="); ok {
				flags["--title"], rest = v, rest[1:]
				continue
			}
			switch rest[0] {
			case "--generate-title":
				if f.namesNot {
					return nil, errors.New("t3 thread: unknown flag --generate-title")
				}
				generate, rest = true, rest[1:]
				continue
			case "--option":
				opts = append(opts, rest[1])
			default:
				flags[rest[0]] = rest[1]
			}
			rest = rest[2:]
		}
		title, titled := flags["--title"]
		delete(flags, "--title")
		if len(rest) != 2 || rest[1] != "-" || (flags["--provider"] == "") != (flags["--model"] == "") || len(flags) > 2 ||
			(len(opts) > 0 && flags["--provider"] == "") || !titled || strings.TrimSpace(title) == "" {
			return nil, errors.New("t3 thread: unexpected arguments " + joined)
		}
		f.titles = append(f.titles, strings.Join(slices.DeleteFunc([]string{"cli", title, map[bool]string{true: "generate"}[generate]},
			func(s string) bool { return s == "" }), " "))
		f.launchedIn(cmp.Or(f.startID, "thr-new"), "full-access")
		project := rest[0]
		ran, defOpts, err := f.startModel(project, flags["--provider"], flags["--model"])
		if err != nil {
			return nil, errors.New("t3 thread: " + err.Error())
		}
		opts = append(opts, defOpts...)
		// The command line signs in at full access and passes no mode: the project's default, full access.
		f.launches = append(f.launches, "cli "+ran+" "+cmp.Or(strings.Join(opts, ","), "-")+" full-access/default")
		f.starts = append(f.starts, project+" "+stdin)
		return json.Marshal(map[string]any{"threadId": cmp.Or(f.startID, "thr-new"), "projectId": project, "runId": "run-9"})
	}
	return nil, errors.New("t3: unexpected command " + joined)
}

// useFakeT3Code points the bridge's discovery and command line at f: a T3 home whose state names f's server.
func useFakeT3Code(t *testing.T, f *fakeT3Code) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("T3CODE_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "userdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, _ := json.Marshal(map[string]any{"version": 1, "pid": os.Getpid(), "port": 1, "origin": f.srv.URL, "serverVersion": "0.1.11"})
	if err := os.WriteFile(filepath.Join(home, "userdata", "server-runtime.json"), st, 0o600); err != nil {
		t.Fatal(err)
	}
	swap(t, &Bin, func() string { return "/fake/bin/t3" })
	swap(t, &Run, f.cli)
	swap(t, &Alive, func(int) bool { return true })
	swap(t, &PollInterval, 30*time.Millisecond)
	swap(t, &RestartInterval, 30*time.Millisecond)
}
