//go:build !windows

package openingfreezetest_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/mcpserver"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// asJSONB rewrites raw as the hub's jsonb column gives it back: same values, another key order.
func asJSONB(raw json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return append(json.RawMessage(nil), raw...)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return append(json.RawMessage(nil), raw...)
	}
	return out
}

func (h *hubStore) setTools(tools ...proto.Tool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tools = tools
}

// discoveryLocked is the manager's mcp.tools answer.
func (h *hubStore) discoveryLocked(params json.RawMessage) (map[string]any, error) {
	if h.tools == nil {
		return map[string]any{"catalog_digest": "stable-catalog", "tools": []proto.Tool{}}, nil
	}
	raw, _ := json.Marshal(h.tools)
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	reply := map[string]any{"catalog_digest": digest, "tools": h.tools, "folding": true, "revision": digest}
	var query struct {
		CatalogOnly bool   `json:"catalog_only"`
		Revision    string `json:"revision"`
	}
	_ = json.Unmarshal(params, &query)
	if query.CatalogOnly && h.probesFail {
		h.failed++
		return nil, errors.New("the catalog check failed")
	}
	if query.CatalogOnly || query.Revision == digest {
		delete(reply, "tools")
		reply["unchanged"] = !query.CatalogOnly
	}
	return reply, nil
}

// listToolsOverMCP is a CLI's MCP client and the personad mcp it starts, in one process below the CLI: it writes the
// initialize instructions and the tools/list result as they came to one more line of path.
func listToolsOverMCP(path string) int {
	in, requests := io.Pipe()
	replies, out := io.Pipe()
	go func() { _ = mcpserver.Serve(context.Background(), "fixture", in, out) }()
	lines := bufio.NewScanner(replies)
	lines.Buffer(nil, 8<<20)
	var record []byte
	for _, method := range []string{"initialize", "tools/list"} {
		fmt.Fprintf(requests, `{"jsonrpc":"2.0","id":1,"method":%q,"params":{"clientInfo":{"name":"codex"}}}`+"\n", method)
		for lines.Scan() && !strings.Contains(lines.Text(), `"id":1`) {
		}
		record = append(append(record, lines.Bytes()...), '\t')
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 1
	}
	defer f.Close()
	if _, err := f.Write(append(record, '\n')); err != nil {
		return 1
	}
	return 0
}

func tool(name, description string) proto.Tool {
	return proto.Tool{Name: name, Description: description, InputSchema: json.RawMessage(`{"type":"object","properties":{"z":{"type":"string"},"a":{"type":"integer","maximum":9007199254740993}}}`)}
}

var (
	toolsV1 = []proto.Tool{tool("ask_user", "Ask <the owner> & wait 提问"), tool("kb_search", "Search")}
	toolsV2 = []proto.Tool{tool("ask_user", "Ask, reworded"), tool("brand_new", "Added")}
)

// listsOf is what the conversation's processes advertised, in order.
func listsOf(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

type listConversation struct {
	launcher  string
	tools     func(session string) string // the file its processes list to
	prepare   func(session string)        // before its first restart
	newThread func()                      // before a second conversation
}

// testToolListFrozen drives one conversation of c through a changed catalog, an eviction, a node restart and a
// compaction, over the real node socket. Expected lists are the bytes captured from the first process.
func testToolListFrozen(t *testing.T, home string, store *hubStore, c listConversation, start func(*nodeHarness) func()) {
	cwd := identity.AssistantDir(home)
	config := map[string]any{"codex": map[string]any{"discovery": false, "homes": []string{home}}}
	h := startNodeHarness(t, store, true, config)
	stop := start(h)
	prepare := func() {
		t.Helper()
		h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": "# Prompt\n"}, nil)
	}
	send := func(session, text string) string {
		t.Helper()
		params := map[string]any{"cwd": cwd, "launcher": c.launcher, "text": text}
		if session != "" {
			params["session_id"] = session
		}
		var reply struct {
			SessionID string `json:"session_id"`
		}
		h.mustSendSettled(params, &reply)
		if session != "" {
			reply.SessionID = session
		}
		h.waitIdle(reply.SessionID)
		return reply.SessionID
	}
	recorded := func(session string) bool {
		return strings.Contains(string(store.getState(session)), `"tool_list"`)
	}

	store.setTools(toolsV1...)
	prepare()
	a := send("", "hello")
	lists := listsOf(t, c.tools(a))
	if len(lists) == 0 || !strings.Contains(lists[0], "kb_search") || !strings.Contains(lists[0], "persona_tool_call") {
		t.Fatalf("the first process advertised %v", lists)
	}
	want := lists[len(lists)-1]
	waitUntil(t, 10*time.Second, "tool list recorded", func() bool { return recorded(a) })

	store.setTools(toolsV2...)
	before := len(listsOf(t, c.tools(a)))
	send(a, "after the catalog changed")
	if lists = listsOf(t, c.tools(a)); len(lists) != before && lists[len(lists)-1] != want || c.launcher != "fixture-agy" && len(lists) != before {
		t.Fatalf("a changed catalog restarted the conversation: %d lists after %d", len(lists), before)
	}

	c.prepare(a)
	h.mustCall("session.close", map[string]any{"session_id": a}, nil)
	stop()
	h.stop()
	h = startNodeHarness(t, store, true, config)
	stop = start(h)
	prepare()
	before = len(listsOf(t, c.tools(a)))
	send(a, "after a node restart")
	if lists = listsOf(t, c.tools(a)); len(lists) == before || lists[len(lists)-1] != want {
		t.Fatalf("after a restart (%d lists, then %d) the conversation advertises\n%s\nwant\n%s", before, len(lists), lists[len(lists)-1], want)
	}

	if c.newThread != nil {
		c.newThread()
	}
	b := send("", "a new conversation")
	if lists := listsOf(t, c.tools(b)); b == a || !strings.Contains(lists[len(lists)-1], "brand_new") || strings.Contains(lists[len(lists)-1], "kb_search") {
		t.Fatalf("a new conversation (%s) advertises\n%s", b, lists[len(lists)-1])
	}

	if c.launcher == "fixture-agy" {
		h.mustCall("assistant.compact", map[string]any{"session_id": a}, nil)
	} else {
		send(a, "TRIGGER_COMPACT")
	}
	waitUntil(t, 10*time.Second, "needs_refresh persisted", func() bool {
		return strings.Contains(string(store.getState(a)), `"needs_refresh":true`)
	})
	h.waitIdle(a)
	current := afterCompaction(t, store, a, want, func() string {
		before = len(listsOf(t, c.tools(a)))
		send(a, "after the compaction")
		if lists = listsOf(t, c.tools(a)); len(lists) == before {
			return want // the process with the old list took it
		}
		return lists[len(lists)-1]
	})
	if !strings.Contains(current, "brand_new") || strings.Contains(current, "kb_search") {
		t.Fatalf("after a compaction the conversation advertises\n%s", current)
	}
	waitUntil(t, 10*time.Second, "refreshed list recorded", func() bool {
		return strings.Contains(string(store.getState(a)), "brand_new")
	})

	store.setTools(toolsV1...)
	h.mustCall("session.close", map[string]any{"session_id": a}, nil)
	send(a, "the new list stays too")
	if lists = listsOf(t, c.tools(a)); lists[len(lists)-1] != current {
		t.Fatalf("the refreshed list changed to\n%s\nwant\n%s", lists[len(lists)-1], current)
	}
	stop()
}

// afterCompaction sends until the conversation takes the current opening and returns it. A message that reaches a runtime
// still finishing the compaction's turn goes in on the old one, byte for byte, and leaves the record to the next.
func afterCompaction(t *testing.T, store *hubStore, session, old string, send func() string) string {
	t.Helper()
	for range 4 {
		if got := send(); got != old {
			return got
		}
		if !strings.Contains(string(store.getState(session)), `"needs_refresh":true`) {
			t.Fatalf("the record was refreshed but the conversation still runs on\n%s", old)
		}
	}
	t.Fatal("four messages after a compaction all went in on the old opening")
	return ""
}

func listFixture(t *testing.T, prefix string) (home, bin string) {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	setupIsolatedEnv(t, home)
	bin = filepath.Join(home, "bin")
	for _, dir := range []string{bin, filepath.Join(home, "trace"), identity.AssistantDir(home), filepath.Join(home, ".codex")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCP_LIST", self)
	t.Setenv("CAPTURE_DIR", filepath.Join(home, "trace"))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return home, bin
}

func noRuntime(*nodeHarness) func() { return func() {} }

func TestClaudeToolListFrozenUntilCompaction(t *testing.T) {
	home, bin := listFixture(t, "ot-claude-")
	fakeexe.Write(t, filepath.Join(bin, "claude"), fakeClaude)
	testToolListFrozen(t, home, newHubStore(), listConversation{
		launcher: "claude",
		tools:    func(session string) string { return filepath.Join(home, "trace", session+".tools") },
		prepare:  func(string) {},
	}, noRuntime)
}

// A failed catalog check after a compaction is no proof that the old list is current: the message goes in on the process
// that is there, and the record waits for a send whose check is answered. A changed prompt replaces the process whatever
// the check says, so the record advances with the text that was sent.
func TestToolListRefreshWaitsForACatalogCheck(t *testing.T) {
	for _, changed := range []string{"tools", "prompt"} {
		t.Run(changed, func(t *testing.T) {
			home, bin := listFixture(t, "ot-check-")
			fakeexe.Write(t, filepath.Join(bin, "claude"), fakeClaude)
			cwd, store := identity.AssistantDir(home), newHubStore()
			h := startNodeHarness(t, store, true, map[string]any{"codex": map[string]any{"discovery": false, "homes": []string{home}}})
			prepare := func(prompt string) {
				t.Helper()
				h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": prompt}, nil)
			}
			var session string
			trace := func(suffix string) []string { return listsOf(t, filepath.Join(home, "trace", session+suffix)) }
			// send delivers one message exactly once.
			send := func(text string) {
				t.Helper()
				params := map[string]any{"cwd": cwd, "launcher": "claude", "text": text}
				if session != "" {
					params["session_id"] = session
				}
				var reply struct {
					SessionID string `json:"session_id"`
				}
				said := len(trace(".said"))
				h.mustSendSettled(params, &reply)
				if session == "" {
					session = reply.SessionID
				}
				h.waitIdle(session)
				if got := trace(".said"); len(got) != said+1 || !strings.Contains(got[said], text) {
					t.Fatalf("%q reached the model as %q", text, got[said:])
				}
			}
			type record struct {
				Revision     int64  `json:"revision"`
				Fixed        string `json:"fixed_instructions"`
				Tools        string `json:"tool_list"`
				NeedsRefresh bool   `json:"needs_refresh"`
			}
			stored := func(what string, ok func(record) bool) (r record) {
				t.Helper()
				waitUntil(t, 10*time.Second, what, func() bool {
					var state struct {
						Opening record `json:"opening_freeze"`
					}
					_ = json.Unmarshal(store.getState(session), &state)
					r = state.Opening
					return ok(r)
				})
				return r
			}
			checksFail := func(fail bool) (failed int) {
				store.mu.Lock()
				defer store.mu.Unlock()
				failed, store.failed, store.probesFail = store.failed, 0, fail
				return failed
			}

			store.setTools(toolsV1...)
			prepare("# Prompt one\n")
			send("hello")
			want := trace(".tools")
			stored("the first record", func(r record) bool { return strings.Contains(r.Tools, "kb_search") })
			h.mustSendSettled(map[string]any{"cwd": cwd, "launcher": "claude", "session_id": session, "text": "TRIGGER_COMPACT"}, nil)
			compacted := stored("needs_refresh", func(r record) bool { return r.NeedsRefresh })
			h.waitIdle(session)

			tools := "kb_search"
			if changed == "tools" {
				tools = "brand_new"
				store.setTools(toolsV2...)
			} else {
				prepare("# Prompt two\n")
			}
			checksFail(true)
			failed := 0
			for i := 0; i < 4 && failed == 0; i++ { // one that finds the compaction still settling checks nothing
				send(fmt.Sprintf("while the check fails %d", i))
				failed = checksFail(true)
			}
			if failed == 0 {
				t.Fatal("no catalog check failed")
			}
			if changed == "tools" {
				if got := trace(".tools"); len(got) != len(want) {
					t.Fatalf("a failed check started another process: %d lists after %d", len(got), len(want))
				}
				if r := stored("the record", func(record) bool { return true }); r != compacted {
					t.Fatalf("the record moved from\n%+v\nto\n%+v", compacted, r)
				}
				checksFail(false)
				afterCompaction(t, store, session, want[len(want)-1], func() string {
					send("once the check is answered")
					got := trace(".tools")
					return got[len(got)-1]
				})
			}
			next := stored("the refreshed record", func(r record) bool { return !r.NeedsRefresh && strings.Contains(r.Tools, tools) })
			sent := capturesForSession(readClaudeCaptures(t, filepath.Join(home, "trace")), session)
			if system := sent[len(sent)-1].System; next.Revision != compacted.Revision+1 || next.Fixed == "" || !strings.Contains(system, strings.TrimSpace(next.Fixed)) ||
				strings.Contains(system, "# Prompt two") != (changed == "prompt") {
				t.Fatalf("after revision %d the record is %+v and the model runs on\n%s", compacted.Revision, next, system)
			}
			if got := trace(".tools"); !strings.Contains(got[len(got)-1], tools) {
				t.Fatalf("the conversation advertises\n%s", got[len(got)-1])
			}
		})
	}
}

func TestCodexToolListFrozenUntilCompaction(t *testing.T) {
	home, bin := listFixture(t, "ot-codex-")
	for name, value := range map[string]string{"PERSONA_FAKE_CODEX_OPENING": "1", "PERSONA_FAKE_CODEX_TRACE": filepath.Join(home, "trace"),
		"PERSONA_FAKE_CODEX_ADDRESS": filepath.Join(home, "codex-addr"), "PERSONA_FAKE_CODEX_COMPLETE": "1", "PERSONA_FAKE_CODEX_LAZY": "1"} {
		t.Setenv(name, value)
	}
	self := os.Getenv("MCP_LIST")
	fakeexe.Write(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexec "+strconv.Quote(self)+" -test.run='^TestFakeCodexOpeningServer$'\n")
	testToolListFrozen(t, home, newHubStore(), listConversation{
		launcher: "codex",
		tools:    func(string) string { return filepath.Join(home, "trace", "tools") },
		prepare:  func(string) { t.Setenv("PERSONA_FAKE_CODEX_LOOKUP_HOME", "1") },
		newThread: func() {
			if err := os.WriteFile(filepath.Join(home, "trace", "next-thread"), []byte(codexRawThreadB), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}, noRuntime)
}

func TestAntigravityToolListFrozenUntilCompaction(t *testing.T) {
	home, _ := listFixture(t, "ot-agy-")
	fixture := newAgyFixture(t, home)
	testToolListFrozen(t, home, newHubStore(), listConversation{
		launcher: "fixture-agy",
		tools:    func(session string) string { return filepath.Join(home, "trace", session+".tools") },
		prepare:  func(string) {},
	}, fixture.start)
}

// The skill section of Antigravity's policy is the one of the first turn, the shared directory is hidden from its own
// listing, and a compaction takes the current skills.
func TestAntigravitySkillListFrozenUntilCompaction(t *testing.T) {
	home, _ := listFixture(t, "ot-skills-")
	t.Setenv("MCP_LIST", "")
	fixture := newAgyFixture(t, home)
	cwd := identity.AssistantDir(home)
	shared := filepath.Join(cwd, ".agents", "skills")
	write := func(name, description string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(shared, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(shared, name, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: "+description+"\n---\nbody\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store := newHubStore()
	config := map[string]any{"codex": map[string]any{"discovery": false, "homes": []string{home}}}
	h := startNodeHarness(t, store, true, config)
	stop := fixture.start(h)
	send := func(session, text string) (string, string) {
		t.Helper()
		h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": "# Prompt\n"}, nil)
		params := map[string]any{"cwd": cwd, "launcher": "fixture-agy", "text": text}
		if session != "" {
			params["session_id"] = session
		}
		var reply struct {
			SessionID string `json:"session_id"`
		}
		h.mustSendSettled(params, &reply)
		if session == "" {
			session = reply.SessionID
		}
		h.waitIdle(session)
		var policy string
		waitUntil(t, 10*time.Second, "the policy of "+text, func() bool {
			for _, line := range listsOf(t, fixture.captureLog) {
				var c struct {
					Method, RawID, Text string
					Extra               any
				}
				if json.Unmarshal([]byte(line), &c) != nil || c.Method != "session/prompt" || "fixture-agy-"+c.RawID != session {
					continue
				}
				if sent, _ := c.Extra.(string); strings.Contains(sent, text) {
					policy = c.Text
				}
			}
			return policy != ""
		})
		return session, policy
	}
	hidden := func(session string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(fixture.agyDir, "persona-supervision", strings.TrimPrefix(session, "fixture-agy-"), "skills", ".agents", "skills.json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	write("alpha", "First")
	write("beta", "Second")
	a, want := send("", "hello")
	if !strings.Contains(want, "): First") || !strings.Contains(want, "): Second") || !strings.Contains(hidden(a), filepath.Join(cwd, ".agents", "skills", "alpha")) {
		t.Fatalf("first policy\n%s\nhidden %s", want, hidden(a))
	}
	write("alpha", "Replaced")
	write("gamma", "Added")
	if err := os.RemoveAll(filepath.Join(shared, "beta")); err != nil {
		t.Fatal(err)
	}
	if _, got := send(a, "after the skills changed"); got != want || !strings.Contains(hidden(a), "gamma") {
		t.Fatalf("policy now\n%s\nwant\n%s\nhidden %s", got, want, hidden(a))
	}
	stop()
	h.stop()
	h = startNodeHarness(t, store, true, config)
	stop = fixture.start(h)
	defer stop()
	if _, got := send(a, "after a restart"); got != want {
		t.Fatalf("policy after a restart\n%s\nwant\n%s", got, want)
	}
	if _, got := send("", "a new conversation"); !strings.Contains(got, "): Replaced") || !strings.Contains(got, "): Added") || strings.Contains(got, "): Second") {
		t.Fatalf("a new conversation gets\n%s", got)
	}
	h.mustCall("assistant.compact", map[string]any{"session_id": a}, nil)
	waitUntil(t, 10*time.Second, "needs_refresh persisted", func() bool {
		return strings.Contains(string(store.getState(a)), `"needs_refresh":true`)
	})
	h.waitIdle(a)
	got := afterCompaction(t, store, a, want, func() string { _, policy := send(a, "after the compaction"); return policy })
	if !strings.Contains(got, "): Replaced") || !strings.Contains(got, "): Added") || strings.Contains(got, "): Second") {
		t.Fatalf("after a compaction\n%s", got)
	}
}
