package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// openingNode is a node with one conversation: its live catalog, which a test changes, and its opening record.
type openingNode struct {
	mu      sync.Mutex
	tools   []proto.Tool
	rev     string
	changed chan struct{}
	older   bool // it does not know mcp.opening_list
	record  string
	offers  int
	calls   []string
	refuse  string // the answer of a call it does not permit now
	saved   func(record string)
}

func openingTool(name, description string, deferred bool) proto.Tool {
	return proto.Tool{Name: name, Description: description, DeferLoading: deferred, InputSchema: json.RawMessage(`{"type":"object","properties":{"z":{"type":"string"},"a":{"type":"string","description":"<b> & c"}}}`)}
}

func newOpeningNode(t *testing.T) *openingNode {
	t.Helper()
	old := dialNode
	t.Cleanup(func() { dialNode = old })
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv("PERSONA_SESSION_ID", "chat")
	n := &openingNode{}
	n.set("r1", openingTool("ask_user", "Ask", false), openingTool("kb_search", "Search", false), openingTool("mail_send", "Send", true))
	dialNode = n.dial
	return n
}

func (n *openingNode) set(rev string, tools ...proto.Tool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.changed != nil {
		close(n.changed)
	}
	n.tools, n.rev, n.changed = tools, rev, make(chan struct{})
}

func (n *openingNode) dial(ctx context.Context, req any) ([]byte, error) {
	m := req.(map[string]any)
	n.mu.Lock()
	defer n.mu.Unlock()
	switch m["kind"] {
	case "mcp.tools":
		if cursor := m["input"].(map[string]string); cursor["revision"] == n.rev {
			changed := n.changed
			n.mu.Unlock()
			select {
			case <-changed:
			case <-ctx.Done():
			}
			n.mu.Lock()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		reply := assistantwire.MCPLocalToolsReply{Session: "chat", OpeningList: n.record}
		reply.Tools, reply.Revision, reply.Folding = n.tools, n.rev, true
		return json.Marshal(reply)
	case "mcp.opening_list":
		if n.older {
			return []byte(`{"error":"unknown kind"}`), nil
		}
		n.offers++
		if n.record == "" {
			n.record = m["input"].(map[string]string)["opening_list"]
			if n.saved != nil {
				n.saved(n.record)
			}
		}
		return json.Marshal(assistantwire.MCPOpeningList{List: n.record, Pinned: true})
	case "mcp.call":
		name := m["name"].(string)
		n.calls = append(n.calls, name)
		if n.refuse != "" {
			return json.Marshal(proto.TextResult(n.refuse, true))
		}
		for _, tool := range n.tools {
			if tool.Name == name {
				return json.Marshal(proto.TextResult("ran "+name, false))
			}
		}
		return json.Marshal(proto.TextResult("unknown tool "+name, true))
	}
	return []byte(`{}`), nil
}

type openingClient struct {
	t     *testing.T
	in    io.Writer
	lines chan string
	notes int
}

func dialOpening(t *testing.T, serve func(in io.Reader, out io.Writer) error) *openingClient {
	t.Helper()
	in, w := io.Pipe()
	r, out := io.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); _ = serve(in, out); _ = out.Close() }()
	c := &openingClient{t: t, in: w, lines: make(chan string, 32)}
	go func() {
		defer close(c.lines)
		sc := bufio.NewScanner(r)
		sc.Buffer(nil, 8<<20)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
	}()
	t.Cleanup(func() { _ = w.Close(); <-done })
	return c
}

func serveOpening(in io.Reader, out io.Writer) error {
	return Serve(context.Background(), "test", in, out)
}

// ask returns the raw result of one request, counting the list_changed notifications before it.
func (c *openingClient) ask(method, params string) string {
	c.t.Helper()
	if _, err := io.WriteString(c.in, `{"jsonrpc":"2.0","id":7,"method":"`+method+`","params":`+params+"}\n"); err != nil {
		c.t.Fatal(err)
	}
	for {
		select {
		case line, ok := <-c.lines:
			if !ok {
				c.t.Fatal("the server ended")
			}
			var msg struct {
				Method string
				Result json.RawMessage
				Error  json.RawMessage
			}
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				c.t.Fatal(err)
			}
			if msg.Method == "notifications/tools/list_changed" {
				c.notes++
				continue
			}
			return string(msg.Result) + string(msg.Error)
		case <-time.After(20 * time.Second):
			c.t.Fatalf("no answer to %s", method)
		}
	}
}

func (c *openingClient) open(client string) (instructions, list string) {
	c.t.Helper()
	var hello struct{ Instructions string }
	if err := json.Unmarshal([]byte(c.ask("initialize", `{"clientInfo":{"name":"`+client+`"}}`)), &hello); err != nil {
		c.t.Fatal(err)
	}
	return hello.Instructions, c.ask("tools/list", `{}`)
}

func changeEveryTool(n *openingNode) {
	n.set("r2", openingTool("ask_user", "Ask, reworded", false), openingTool("brand_new", "Added eager", false),
		openingTool("later_tool", "Added deferred", true), openingTool("mail_send", "Send", true))
}

// The list and the instructions of a conversation stay byte for byte what its first process sent, through added,
// changed and removed tools and a new process, for each client.
func TestOpeningListStaysTheFirstOne(t *testing.T) {
	for _, client := range []string{"claude-code", "codex", "antigravity-client"} {
		t.Run(client, func(t *testing.T) {
			n := newOpeningNode(t)
			first := dialOpening(t, serveOpening)
			wantInstructions, want := first.open(client)
			if !strings.Contains(want, `"ask_user"`) || !strings.Contains(want, foldCallTool) || n.offers != 1 {
				t.Fatalf("first list %s after %d offers", want, n.offers)
			}
			changeEveryTool(n)
			first.ask("tools/call", `{"name":"persona_tools_search","arguments":{"names":["brand_new"]}}`) // the live catalog is in
			if got := first.ask("tools/list", `{}`); got != want || first.notes != 0 {
				t.Fatalf("%d list_changed, list now\n%s\nwant\n%s", first.notes, got, want)
			}
			second := dialOpening(t, serveOpening)
			if instructions, got := second.open(client); got != want || instructions != wantInstructions {
				t.Fatalf("a new process sent\n%s\n%s\nwant\n%s\n%s", instructions, got, wantInstructions, want)
			}
			// A compaction clears the record: the next process takes the current catalog.
			n.mu.Lock()
			n.record = ""
			n.mu.Unlock()
			if _, got := dialOpening(t, serveOpening).open(client); got == want || !strings.Contains(got, "brand_new") || !strings.Contains(got, "reworded") {
				t.Fatalf("after a compaction the list is\n%s", got)
			}
		})
	}
}

func TestOpeningListReachesWhatChanged(t *testing.T) {
	n := newOpeningNode(t)
	_, _ = dialOpening(t, serveOpening).open("codex")
	changeEveryTool(n)
	c := dialOpening(t, serveOpening)
	c.open("codex")

	found := c.ask("tools/call", `{"name":"persona_tools_search","arguments":{"names":["brand_new","ask_user","kb_search"]}}`)
	if !strings.Contains(found, "Added eager") || !strings.Contains(found, "reworded") || strings.Contains(found, "kb_search") {
		t.Fatalf("search answers with the frozen definitions: %s", found)
	}
	for _, name := range []string{"brand_new", "later_tool"} {
		if got := c.ask("tools/call", `{"name":"persona_tool_call","arguments":{"name":"`+name+`","arguments":{}}}`); !strings.Contains(got, "ran "+name) {
			t.Fatalf("%s through the meta-tool: %s", name, got)
		}
	}
	if got := c.ask("tools/call", `{"name":"ask_user","arguments":{}}`); !strings.Contains(got, "ran ask_user") {
		t.Fatalf("a kept tool: %s", got)
	}
	if got := c.ask("tools/call", `{"name":"kb_search","arguments":{}}`); !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "kb_search is no longer available") {
		t.Fatalf("a removed tool: %s", got)
	}
	if got := c.ask("tools/call", `{"name":"persona_tool_call","arguments":{"name":"kb_search","arguments":{}}}`); !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "not in this session's permitted") {
		t.Fatalf("a removed tool through the meta-tool: %s", got)
	}
	// The list still names it; the node decides on every call.
	n.mu.Lock()
	n.refuse = "not permitted now"
	n.mu.Unlock()
	if got := c.ask("tools/call", `{"name":"ask_user","arguments":{}}`); !strings.Contains(got, "not permitted now") || !strings.Contains(got, `"isError":true`) {
		t.Fatalf("a revoked tool: %s", got)
	}
}

func TestOpeningListOnlyForAnOwnersFullList(t *testing.T) {
	for name, env := range map[string][2]string{
		"agent": {"PERSONA_ASSISTANT", ""}, "guest": {"PERSONA_GUEST", "1"}, "supervision round": {"PERSONA_TOOL_SET", "supervise"},
		"unfolded program": {"PERSONA_MCP_PLAIN", "listed"},
	} {
		t.Run(name, func(t *testing.T) {
			n := newOpeningNode(t)
			t.Setenv(env[0], env[1])
			n.record = `{"instructions":"owner's","result":{"tools":[{"name":"owner_tool","description":"","inputSchema":{}}]}}`
			if instructions, list := dialOpening(t, serveOpening).open("codex"); n.offers != 0 || strings.Contains(list, "owner_tool") || instructions == "owner's" {
				t.Fatalf("%d offers, %q, list %s", n.offers, instructions, list)
			}
		})
	}
}

// With a node older than the record, the list follows the catalog and the client hears of it, as before.
func TestOpeningListWithAnOlderNode(t *testing.T) {
	n := newOpeningNode(t)
	n.older = true
	c := dialOpening(t, serveOpening)
	_, before := c.open("claude-code")
	changeEveryTool(n)
	deadline := time.After(20 * time.Second)
	for c.notes == 0 {
		select {
		case line := <-c.lines:
			if strings.Contains(line, "list_changed") {
				c.notes++
			}
		case <-deadline:
			t.Fatal("no list_changed from a conversation without a record")
		}
	}
	if after := c.ask("tools/list", `{}`); after == before || !strings.Contains(after, "brand_new") {
		t.Fatalf("the list did not follow the catalog: %s", after)
	}
}

// TestOpeningProxyHarness is personad mcp for TestOpeningListThroughAntigravityProxy.
func TestOpeningProxyHarness(t *testing.T) {
	record := os.Getenv("PERSONA_TEST_OPENING_RECORD")
	if record == "" {
		return
	}
	n := newOpeningNode(t)
	n.saved = func(kept string) {
		if err := os.WriteFile(record, []byte(kept), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if kept, err := os.ReadFile(record); err == nil {
		n.record = string(kept)
		changeEveryTool(n)
	}
	if err := serveOpening(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0) // stdout is the child's real MCP transport.
}

func TestOpeningListThroughAntigravityProxy(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for the Antigravity proxy")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := filepath.Abs("../../../integrations/antigravity/mcp-proxy.mjs")
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "record")
	serve := func(in io.Reader, out io.Writer) error {
		cmd := exec.Command(node, proxy, self, "-test.run=^TestOpeningProxyHarness$")
		cmd.Env = append(os.Environ(), "PERSONA_TEST_OPENING_RECORD="+record)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, os.Stderr
		return cmd.Run()
	}
	var want string
	t.Run("first process", func(t *testing.T) { _, want = dialOpening(t, serve).open("antigravity") })
	if _, err := os.Stat(record); err != nil || !strings.Contains(want, "ask_user") {
		t.Fatalf("no record after the first process (%v), list %s", err, want)
	}
	t.Run("changed catalog, new process", func(t *testing.T) {
		if _, got := dialOpening(t, serve).open("antigravity"); got != want {
			t.Fatalf("Antigravity gets\n%s\nwant\n%s", got, want)
		}
	})
}
