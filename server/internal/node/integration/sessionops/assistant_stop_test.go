package sessionops_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// What the manager sees when it stops or closes an assistant conversation, for each of the four that can run one: a
// plugin, Cursor, a local Claude Code and a local Codex.

const assistantInterruptWant = `{"reason":"assistant_stop","session_id":%q,"source":"user_interrupt"}`

func wantAssistantInterrupt(id string) string { return fmt.Sprintf(assistantInterruptWant, id) }

// alive says whether the runner-managed process the metadata describes still runs, identified by its start time.
func alive(meta runnerproto.Metadata) bool {
	return (osproc.ProcIdentity{Start: meta.ChildStartTime}).StillIs(meta.ChildPID)
}

// waitFile waits until path exists, synchronizing the test with a real step of the Codex fake process.
func waitFile(t *testing.T, path string) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(patience)
	defer timeout.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("timed out waiting for %s", path)
		}
	}
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// assistantStopCause reads the stop cause the manager gets through session.info.
func assistantStopCause(t *testing.T, n *testNode, id string) string {
	t.Helper()
	var info struct {
		StopCause string `json:"stop_cause"`
	}
	if got := n.ask("session.info", id, nil); json.Unmarshal([]byte(got.result), &info) != nil {
		t.Fatalf("session.info %s: %+v", id, got)
	}
	return info.StopCause
}

// TestAssistantInterruptPlugin fixes the two entry names and the routed/unrouted calls for an assistant conversation
// a plugin runs: the plugin is asked once per call with the assistant stop words, the manager reads ok, and the stop
// cause is recorded. A runtime route naming the owner is honored; a runtime route naming another id is ignored, and the
// plugin that actually runs the conversation is stopped (assistant runtime selection precedes lease validation).
func TestAssistantInterruptPlugin(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme, id := n.assistantOn("acme", true, func(string) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		for _, method := range interruptMethods {
			read(t, n.ask(method, id, nil), delivered)
			read(t, n.ask(method, id, leased(proto.SessionRouteRuntime, "acme/"+id)), delivered)
		}
		want := wantAssistantInterrupt(id)
		if asked := acme.asked(interrupt); len(asked) != 4 || !slices.Equal(asked, []string{want, want, want, want}) {
			t.Fatalf("the plugin was asked %v, want four %s", asked, want)
		}
		if cause := assistantStopCause(t, n, id); cause != "user" {
			t.Errorf("stop cause = %q, want user", cause)
		}
		// turnOwner resolves an assistant runtime before validating the lease: a runtime route naming another id is
		// ignored and the plugin that actually runs the conversation is stopped (current behavior).
		before := len(acme.asked(interrupt))
		read(t, n.ask(interrupt, id, leased(proto.SessionRouteRuntime, "ghost/"+id)), delivered)
		if got := acme.asked(interrupt)[before:]; !slices.Equal(got, []string{want}) {
			t.Errorf("a ghost runtime route stopped %v, want the real owner once %s", got, want)
		}
	})
}

// TestAssistantInterruptIdlePlugin: an idle assistant turn is still handed to the plugin's Interrupt (the node does not
// project turn end back into the answer), and the manager still reads ok.
func TestAssistantInterruptIdlePlugin(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme, id := n.assistantOn("acme", true, func(string) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		acme.lists(id, proto.StatusIdle, 2)
		read(t, n.ask(interrupt, id, nil), delivered)
		if asked := acme.asked(interrupt); len(asked) != 1 || asked[0] != wantAssistantInterrupt(id) {
			t.Errorf("idle interrupt reached the plugin as %v", asked)
		}
	})
}

// TestAssistantInterruptRuntimeAwayAndCloseSuccess: when the plugin connection is gone the interrupt is answered
// runtime_away with nothing delivered, while a close of the same assistant session still succeeds: the runtime branch
// only interrupts a listed working row and always returns ok.
func TestAssistantInterruptRuntimeAwayAndCloseSuccess(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		acme, id := n.assistantOn("acme", true, func(string) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		acme.conn.Close()
		n.untilRow("the plugin left the list", id, func(s proto.Session) bool { return s.SessionID == "" })
		read(t, n.ask(interrupt, id, nil), away("acme"))
		read(t, n.ask("session.close", id, nil), delivered)
	})
}

// TestAssistantInterruptCursor fixes the Cursor carrier: the same assistant stop words reach the ACP connection under
// both entry names and with its runtime route; a forced close is refused agent_busy.
func TestAssistantInterruptCursor(t *testing.T) {
	drivers := &agentexec.Registry{}
	if err := agentexec.RegisterBuiltins(drivers); err != nil {
		t.Fatal(err)
	}
	n := startNode(t, drivers)
	n.configure()
	dir := filepath.Join(filepath.Dir(n.socket), "assistant")
	p := closable("cursor-acp", nil)
	p.caps["start"] = true
	answer := p.answer
	p.answer = func(c *pluginConn, method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": "cursor-1", "cwd": dir, "status": proto.StatusIdle}}, nil
		}
		return answer(c, method, params)
	}
	acp := n.connect(p)
	n.must("assistant.send", map[string]any{"launcher": "cursor", "cwd": dir, "text": "hi",
		"permission_mode": proto.ModePlan, "permission_mode_explicit": true})

	for _, method := range interruptMethods {
		read(t, n.ask(method, "cursor-1", nil), delivered)
		read(t, n.ask(method, "cursor-1", leased(proto.SessionRouteRuntime, "cursor-acp/cursor-1")), delivered)
	}
	want := wantAssistantInterrupt("cursor-1")
	if asked := acp.asked(interrupt); len(asked) != 4 || !slices.Equal(asked, []string{want, want, want, want}) {
		t.Fatalf("Cursor got %v, want four %s", asked, want)
	}
	if cause := assistantStopCause(t, n, "cursor-1"); cause != "user" {
		t.Errorf("stop cause = %q, want user", cause)
	}
	// Force close is refused for every assistant session; the ACP connection is not closed.
	before := len(acp.asked(closing))
	read(t, n.ask(closing, "cursor-1", map[string]any{"force": true}),
		notSent("agent_busy", "the Agent is no longer waiting for confirmation"))
	if got := len(acp.asked(closing)); got != before {
		t.Errorf("force close asked Cursor to close %d more times", got-before)
	}
}

// TestAssistantInterruptHostedClaude fixes the local Claude process carrier: the first interrupt stops the process and
// the manager reads ok; a later interrupt after it exited is also ok; the stop cause is recorded on the transcript.
// A terminal route reaches the assistant branch; runtime/app-server routes name no owner here and are refused.
func TestAssistantInterruptHostedClaude(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id, meta := n.startClaude()
	home := os.Getenv("HOME")
	cwd := filepath.Join(home, ".persona", "assistant")
	writeClaudeTranscript(t, home, cwd, id, finishedClaudeLines(cwd)...)

	// Routes the node cannot lease are refused before the process is touched.
	for _, route := range []proto.SessionRouteKind{proto.SessionRouteRuntime, proto.SessionRouteAppServer} {
		have := n.ask(interrupt, id, leased(route, "acme/"+id))
		read(t, have, unavailable(route, "acme/"+id))
		if !alive(meta) {
			t.Fatalf("the refused %s route stopped the process", route)
		}
	}

	// A terminal route is ignored by the assistant branch: the process is stopped.
	read(t, n.ask(interrupt, id, leased(proto.SessionRouteTerminal, "herdr:w9:p9")), delivered)
	n.until("the Claude process to end", func() bool { return !alive(meta) })
	if cause := assistantStopCause(t, n, id); cause != "user" {
		t.Errorf("stop cause = %q, want user", cause)
	}
	// Both entry names after the engine is offline still answer ok (stop is idempotent).
	for _, method := range interruptMethods {
		read(t, n.ask(method, id, nil), delivered)
	}
}

// TestAssistantCloseHostedCodex: closing a local Codex assistant ends its app-server process; interrupting it only
// interrupts the turn and leaves the process running. Force close is refused while the session is an assistant one.
func TestAssistantCloseHostedCodex(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id, ctl, alive := startHostedCodex(t, n, false)

	read(t, n.ask(closing, id, map[string]any{"force": true}),
		notSent("agent_busy", "the Agent is no longer waiting for confirmation"))
	if !alive() {
		t.Fatal("a forced close ended the Codex process")
	}

	read(t, n.ask(interrupt, id, nil), delivered)
	if !alive() {
		t.Fatal("interrupt ended the Codex process; only close must")
	}
	if got := codexInterrupts(t, ctl); len(got) != 1 {
		t.Fatalf("Codex got %d interrupts %v, want one", len(got), got)
	}

	read(t, n.ask(closing, id, nil), delivered)
	n.until("the Codex process to end", func() bool { return !alive() })
	read(t, n.ask(closing, id, nil), delivered)
}

// TestAssistantInterruptCodexKeepsProcess: both entry names send turn/interrupt with the observed turn and keep the
// app-server process alive; the stop cause is visible through session.info.
func TestAssistantInterruptCodexKeepsProcess(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id, ctl, alive := startHostedCodex(t, n, false)
	for _, method := range interruptMethods {
		read(t, n.ask(method, id, nil), delivered)
	}
	if !alive() {
		t.Fatal("interrupt ended the Codex process")
	}
	want := []string{
		`{"threadId":"` + codexThread + `","turnId":"turn-1"}`,
		`{"threadId":"` + codexThread + `","turnId":"turn-1"}`,
	}
	if got := codexInterrupts(t, ctl); !slices.Equal(got, want) {
		t.Errorf("Codex interrupts = %v, want %v", got, want)
	}
	if cause := assistantStopCause(t, n, id); cause != "user" {
		t.Errorf("stop cause = %q, want user", cause)
	}
}

// TestAssistantInterruptCodexIdle: with no turn observed the node sends no turn/interrupt (it still asks the app-server
// to clean background terminals) and answers ok.
func TestAssistantInterruptCodexIdle(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id, ctl, alive := startHostedCodex(t, n, true)
	n.untilRow("the Codex turn to end", id, func(s proto.Session) bool {
		return s.Status == proto.StatusIdle || s.Status == proto.StatusDone
	})
	read(t, n.ask(interrupt, id, nil), delivered)
	if got := codexInterrupts(t, ctl); len(got) != 0 {
		t.Errorf("an idle Codex turn was interrupted: %v", got)
	}
	waitFile(t, filepath.Join(ctl, "cleans"))
	if !alive() {
		t.Fatal("idle interrupt ended the Codex process")
	}
}

// TestAssistantCodexRouteVariants pins the route handling for a local Codex assistant: leased runtime/app-server routes
// to another owner are refused; a terminal route reaches the assistant interrupt path.
func TestAssistantCodexRouteVariants(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id, ctl, alive := startHostedCodex(t, n, false)
	for _, route := range []proto.SessionRouteKind{proto.SessionRouteRuntime, proto.SessionRouteAppServer} {
		read(t, n.ask(interrupt, id, leased(route, "two/"+id)), unavailable(route, "two/"+id))
		if !alive() {
			t.Fatalf("the refused %s route ended the process", route)
		}
	}
	if got := codexInterrupts(t, ctl); len(got) != 0 {
		t.Fatalf("a refused route still sent turn/interrupt: %v", got)
	}
	read(t, n.ask(interrupt, id, leased(proto.SessionRouteTerminal, "herdr:w9:p9")), delivered)
	if !alive() {
		t.Fatal("terminal-routed interrupt ended the Codex process")
	}
	if got := codexInterrupts(t, ctl); len(got) != 1 {
		t.Errorf("terminal route sent %d interrupts, want one", len(got))
	}
}

// TestAssistantUrgentInterruptOrder: an urgent A2A send to a working assistant plugin first stops its turn, does not
// deliver the new message in that call, and reads a2a_turn_interrupted. The plugin's interrupt answer is held with a
// channel so the order is observed on the real in-flight request rather than a sleep.
func TestAssistantUrgentInterruptOrder(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		var interruptOnce, releaseOnce sync.Once
		interrupted := make(chan struct{})
		releaseInterrupt := make(chan struct{})
		// Release the plugin callback even when an assertion ends the test early.
		t.Cleanup(func() { releaseOnce.Do(func() { close(releaseInterrupt) }) })
		sendStarted := make(chan struct{}, 1)
		acme, id := n.assistantOn("acme", true, func(method string) (any, error) {
			if method == interrupt {
				interruptOnce.Do(func() { close(interrupted) })
				<-releaseInterrupt
				return map[string]any{"ok": true}, nil
			}
			if method == send {
				select {
				case sendStarted <- struct{}{}:
				default:
				}
			}
			return map[string]any{"ok": true}, nil
		})
		// Drain the setup message assistantOn sends before the urgent request.
		select {
		case <-sendStarted:
		default:
		}
		beforeSends := len(acme.asked(send))
		replyCh := make(chan reply, 1)
		go func() {
			replyCh <- n.call("session.a2a.send", map[string]any{
				"session_id": id, "text": "now", "client_msg_id": "m-1",
				"a2a_priority": "p0", "a2a_interrupt": true,
			})
		}()
		select {
		case <-interrupted:
		case <-sendStarted:
			t.Fatal("the urgent message was sent before the stop was requested")
		case r := <-replyCh:
			t.Fatalf("the urgent send returned before the plugin was stopped: %+v", r)
		}
		select {
		case <-sendStarted:
			t.Fatal("the message was sent while the interrupt was still in flight")
		default:
		}
		releaseOnce.Do(func() { close(releaseInterrupt) })
		// Publish the idle row a plugin that settled its turn would. The node still aborts without sending; a mutated
		// flow that tries to deliver can pass the settle wait.
		acme.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{
			{"session_id": id, "agent": "acme", "status": proto.StatusIdle, "cwd": "/w"},
		}})
		have := <-replyCh
		select {
		case <-sendStarted:
			t.Fatal("the message was delivered after the stop answered")
		default:
		}
		if have.code != "a2a_turn_interrupted" {
			t.Fatalf("urgent send read %+v, want a2a_turn_interrupted", have)
		}
		want := `{"reason":"urgent_delivery","session_id":"` + id + `","source":"a2a_urgent"}`
		if asked := acme.asked(interrupt); !slices.Equal(asked, []string{want}) {
			t.Errorf("the plugin got %v, want %s", asked, want)
		}
		if got := len(acme.asked(send)); got != beforeSends {
			t.Errorf("the message was delivered after the stop: %v", acme.asked(send)[beforeSends:])
		}
	})
}

// ---- local Codex stdio fake ----

const codexThread = "019a0000-2000-7000-8000-333333333309"

// startHostedCodex has the node start a local Codex assistant on the fake app-server. complete makes the fake finish
// the first turn immediately. It returns the session id, the test-private trace directory and a liveness function.
func startHostedCodex(t *testing.T, n *testNode, complete bool) (string, string, func() bool) {
	t.Helper()
	home := os.Getenv("HOME")
	n.t.Setenv("SHELL", "/bin/sh")
	n.t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
	ctl := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(exe, "'", "'\\''") + "' -test.run='^TestAssistantStopCodexFake$'\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	n.t.Setenv("ASSISTANT_STOP_CODEX_FAKE", "1")
	n.t.Setenv("ASSISTANT_STOP_CODEX_CTL", ctl)
	if complete {
		n.t.Setenv("ASSISTANT_STOP_CODEX_COMPLETE", "1")
	} else {
		n.t.Setenv("ASSISTANT_STOP_CODEX_COMPLETE", "")
	}
	got := n.call("assistant.send", map[string]any{
		"launcher": "codex", "cwd": filepath.Join(home, ".persona", "assistant"), "text": "hello",
	})
	var started struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(got.result), &started); err != nil || started.ID == "" {
		t.Fatalf("assistant.send codex: %+v", got)
	}
	meta := codexRunnerMeta(t, n, started.ID)
	waitFile(t, filepath.Join(ctl, "turnstarts"))
	return started.ID, ctl, func() bool { return alive(meta) }
}

func codexRunnerMeta(t *testing.T, n *testNode, id string) runnerproto.Metadata {
	t.Helper()
	if meta, err := noderunner.ReadMetadata(filepath.Join(n.runners(), id+".json")); err == nil {
		return meta
	}
	entries, err := os.ReadDir(n.runners())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") || !strings.HasPrefix(e.Name(), "proc-") {
			continue
		}
		if meta, err := noderunner.ReadMetadata(filepath.Join(n.runners(), e.Name())); err == nil {
			return meta
		}
	}
	t.Fatalf("no runner metadata for Codex %s", id)
	return runnerproto.Metadata{}
}

func codexInterrupts(t *testing.T, ctl string) []string {
	t.Helper()
	return readLines(t, filepath.Join(ctl, "interrupts"))
}

// TestAssistantStopCodexFake is the relayed Codex app-server: it speaks JSON-RPC over stdio and records the requests
// the node sends. The test process itself only runs when the launcher script relays into it.
func TestAssistantStopCodexFake(t *testing.T) {
	if os.Getenv("ASSISTANT_STOP_CODEX_FAKE") != "1" {
		return
	}
	ctl := os.Getenv("ASSISTANT_STOP_CODEX_CTL")
	complete := os.Getenv("ASSISTANT_STOP_CODEX_COMPLETE") == "1"
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		home = filepath.Join(os.Getenv("HOME"), ".codex")
	}
	record := func(name, line string) {
		if ctl == "" {
			return
		}
		f, err := os.OpenFile(filepath.Join(ctl, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.WriteString(line + "\n")
			_ = f.Close()
		}
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)
	for scanner.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		line := scanner.Bytes()
		if json.Unmarshal(line, &m) != nil || len(m.ID) == 0 || m.Method == "" {
			continue
		}
		record("methods", m.Method)
		switch m.Method {
		case "turn/interrupt":
			record("interrupts", string(m.Params))
		case "thread/backgroundTerminals/clean":
			record("cleans", string(m.Params))
		case "turn/start":
			record("turnstarts", string(m.Params))
		}
		result := map[string]any{}
		switch m.Method {
		case "initialize":
			result = map[string]any{"codexHome": home}
		case "thread/start", "thread/resume":
			result = map[string]any{"thread": map[string]any{"id": codexThread, "path": ""}}
		case "turn/start":
			result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
		case "thread/backgroundTerminals/list":
			result = map[string]any{"data": []any{}}
		case "mcpServerStatus/list":
			result = map[string]any{"data": []any{map[string]any{
				"name":  "persona",
				"tools": map[string]any{"kb_search": 1, "kb_get": 1, "decisions_query": 1},
			}}}
		case "model/list":
			result = map[string]any{"data": []any{}}
		}
		answer := map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result}
		b, _ := json.Marshal(answer)
		fmt.Println(string(b))
		if m.Method == "turn/start" && complete {
			completed := map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{
				"threadId": codexThread, "turn": map[string]any{"id": "turn-1", "status": "completed"},
			}}
			cb, _ := json.Marshal(completed)
			fmt.Println(string(cb))
		}
	}
	os.Exit(0)
}
