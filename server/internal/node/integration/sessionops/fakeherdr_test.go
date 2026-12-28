package sessionops_test

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/proto"
)

// terminal is a herdr server whose one pane runs an agent (Codex by default, Claude when configured).
type terminal struct {
	n *testNode

	mu    sync.Mutex
	gone  bool     // the pane is closed
	typed []string // each request that types into the pane or closes it, "method params", in order

	// Claude configuration. The zero values reproduce the Codex terminal fixture exactly.
	agentKind   string // "claude" to report a Claude agent; "" is the Codex default
	agentStatus string // agent_status for the reported agent
	agentID     string // agent_session id; defaults to the Codex thread
	agentCwd    string // cwd for the reported agent
	screen      string // plain pane.read answer; "" keeps the legacy one-line screen
	screenANSI  string // ansi pane.read answer; "" falls back to screen
	// beforeAnswer, when set, runs after the recorded state is updated but before the reply is written. It may mutate
	// the screen fields under h's lock; it must not call back into h's locking getters. Install it with
	// setBeforeAnswer so the write is synchronized with the serving goroutine.
	beforeAnswer func(method string, params json.RawMessage)
	// errors answers the named method with a herdr RPC error instead of a result.
	errors map[string]herdrError
	ctrlCs int
	// agentLeft makes snapshot/agent.get report no agent while the pane stays (the agent quit, the shell remains).
	agentLeft bool
	// created records workspace.create/tab.create requests as "method params".
	created []string
	// startScripts records the exact bytes of each agent-start-*.sh file the node wrote, keyed by its path, read when
	// the pane.send_input that sources it is answered (the file removes itself on run).
	startScripts map[string]string
}

// herdrError is the wire shape of a herdr error answer.
type herdrError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const pane = "w1:p1"

// startTerminal starts herdr before the node is configured, and makes it the node's terminal engine.
func (n *testNode) startTerminal() *terminal {
	n.t.Helper()
	h := n.listenTerminal()
	n.writeHistory()
	return h
}

// listenTerminal starts the fake herdr socket without writing a Codex history file.
func (n *testNode) listenTerminal() *terminal {
	n.t.Helper()
	listener, err := herdr.Listen(filepath.Join(filepath.Dir(n.codexHome), "herdr.sock"))
	if err != nil {
		n.t.Fatal(err)
	}
	n.t.Cleanup(func() { _ = listener.Close() })
	h := &terminal{n: n}
	n.engine = "herdr"
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go h.serve(conn)
		}
	}()
	return h
}

// configureClaude makes the reported agent a Claude Code session on the pane.
func (h *terminal) configureClaude(id, status, cwd string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agentKind, h.agentStatus, h.agentID, h.agentCwd = "claude", status, id, cwd
}

// configureAgy makes the reported agent an Antigravity (agy) session on the pane. The herdr
// antigravity_cli integration reports the conversation UUID in agent_session with its source,
// which is how the node binds the pane row to the agy conversation.
func (h *terminal) configureAgy(conversation, status, cwd string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agentKind, h.agentStatus, h.agentID, h.agentCwd = "agy", status, conversation, cwd
}

// configureTraex makes the reported agent a TRAE CLI on the pane, which shows Codex's screen.
func (h *terminal) configureTraex(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agentKind, h.agentID = "traex", id
}

// writeHistory leaves the thread's history file on this computer, which is how the node knows a thread no app-server has.
func (n *testNode) writeHistory() {
	n.t.Helper()
	now := time.Now()
	day := filepath.Join(n.codexHome, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(day, 0o700); err != nil {
		n.t.Fatal(err)
	}
	history, _ := json.Marshal(map[string]any{"timestamp": now.UTC(), "type": "session_meta", "payload": map[string]any{"id": thread, "cwd": n.codexHome}})
	if err := os.WriteFile(filepath.Join(day, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl"), append(history, '\n'), 0o600); err != nil {
		n.t.Fatal(err)
	}
}

func (h *terminal) serve(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	var asked struct {
		ID     string          `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(line, &asked) != nil {
		return
	}
	result, hook, rpcErr := h.answer(asked.Method, asked.Params)
	if hook != nil {
		hook(asked.Method, asked.Params)
	}
	reply := map[string]any{"id": asked.ID}
	if rpcErr != nil {
		reply["error"] = rpcErr
	} else {
		reply["result"] = result
	}
	answerLine, _ := json.Marshal(reply)
	_, _ = conn.Write(append(answerLine, '\n'))
}

func (h *terminal) answer(method string, params json.RawMessage) (any, func(string, json.RawMessage), *herdrError) {
	h.mu.Lock()
	// Recorded before any refusal: a call that reaches a gone pane still counts as touching it.
	switch method {
	case "agent.prompt", "pane.send_text", "pane.send_input", "pane.send_keys", "tab.close", "pane.close":
		h.typed = append(h.typed, method+" "+string(params))
	}
	// A gone pane answers every pane/agent call with pane_not_found, as herdr does.
	if h.gone && method != "session.snapshot" {
		h.mu.Unlock()
		return nil, nil, &herdrError{Code: "pane_not_found", Message: "pane not found"}
	}
	kind, status, id, cwd := h.agentKind, h.agentStatus, h.agentID, h.agentCwd
	if kind == "" {
		kind, status, id, cwd = "codex", proto.StatusIdle, thread, h.n.codexHome
	}
	if status == "" {
		status = proto.StatusIdle
	}
	if id == "" {
		id = thread
	}
	if cwd == "" {
		cwd = h.n.codexHome
	}
	agentSession := map[string]any{"kind": "id", "value": id}
	if kind == "agy" {
		agentSession["source"] = "herdr:antigravity_cli"
		agentSession["agent"] = "agy"
	}
	agent := map[string]any{"agent": kind, "agent_status": status, "pane_id": pane, "tab_id": "w1:t1", "workspace_id": "w1",
		"cwd": cwd, "agent_session": agentSession}
	if h.agentLeft {
		agent = map[string]any{"pane_id": pane, "tab_id": "w1:t1", "workspace_id": "w1", "cwd": cwd}
	}
	var result any
	switch method {
	case "session.snapshot":
		agents := []any{}
		if !h.gone && !h.agentLeft {
			agents = []any{agent}
		}
		panes := []any{}
		if !h.gone {
			panes = []any{agent}
		}
		result = map[string]any{"snapshot": map[string]any{"workspaces": []any{}, "tabs": []any{}, "panes": panes, "agents": agents}}
	case "agent.get":
		if h.agentLeft {
			result = map[string]any{"agent": map[string]any{}}
		} else {
			result = map[string]any{"agent": agent}
		}
	case "workspace.create", "tab.create":
		h.created = append(h.created, method+" "+string(params))
		result = map[string]any{
			"workspace": map[string]any{"id": "w1"},
			"tab":       map[string]any{"tab_id": "w1:t1"},
			"root_pane": map[string]any{"pane_id": pane},
		}
	case "pane.read":
		text := h.screen
		if text == "" {
			text = "\n› \n\n  gpt-5 high · ~/w\n"
		}
		if h.screenANSI != "" {
			var asked struct {
				Format string `json:"format"`
			}
			_ = json.Unmarshal(params, &asked)
			if asked.Format == "ansi" {
				text = h.screenANSI
			}
		}
		result = map[string]any{"read": map[string]any{"text": text}}
	case "pane.send_input":
		h.captureStartScriptLocked(params)
	}
	var rpcErr *herdrError
	if e, ok := h.errors[method]; ok {
		e := e
		rpcErr = &e
	}
	hook := h.beforeAnswer
	h.mu.Unlock()
	return result, hook, rpcErr
}

// captureStartScriptLocked reads the agent-start script a pane.send_input sources while the node still has it on
// disk (the script removes itself when the shell runs it). Call with h.mu held.
func (h *terminal) captureStartScriptLocked(params json.RawMessage) {
	var asked struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(params, &asked) != nil {
		return
	}
	m := startScriptPathRE.FindStringSubmatch(asked.Text)
	if m == nil {
		return
	}
	b, err := os.ReadFile(m[1])
	if err != nil {
		return
	}
	if h.startScripts == nil {
		h.startScripts = map[string]string{}
	}
	h.startScripts[m[1]] = string(b)
}

// startScriptPathRE matches the ". /path/agent-start-*.sh" source line typeStart sends.
var startScriptPathRE = regexp.MustCompile(`(\S*agent-start-[^ ]+\.sh)`)

// startScript returns the captured bytes of the start script the node typed into the pane, or "" when none.
func (h *terminal) startScript() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, b := range h.startScripts {
		return b
	}
	return ""
}

// setBeforeAnswer installs the hook the serving goroutine runs after recording a call and before answering. It must
// be called before the request that triggers it, or otherwise synchronized; the write itself takes the lock so it
// never races the serve loop's read.
func (h *terminal) setBeforeAnswer(fn func(method string, params json.RawMessage)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beforeAnswer = fn
}

// setError makes the named method answer a herdr RPC error.
func (h *terminal) setError(method, code, message string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.errors == nil {
		h.errors = map[string]herdrError{}
	}
	h.errors[method] = herdrError{Code: code, Message: message}
}

// setScreen makes every pane.read answer plain and ANSI text.
func (h *terminal) setScreen(plain, ansi string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.screen, h.screenANSI = plain, ansi
}

// markGone makes the snapshot report no agent and no pane.
func (h *terminal) markGone() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gone = true
}

func (h *terminal) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.typed)
}
