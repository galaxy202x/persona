//go:build !windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// cardNode is a whole resident node over a directory of its own, with its hub and a runtime at the other ends. A test
// stops it and starts another over the same directory, as an update does.
type cardNode struct {
	t       *testing.T
	home    string
	cfg     node.LocalConfig
	hubs    chan net.Conn // the hub's connections to the node that runs
	stop    func()
	dropHub func()
	asks    chan cardAsk // the cards that reached the hub
	// manager takes the node's requests and events in place of asks (runtime_card_update_test.go); nil: none.
	manager interface {
		NodeRequest(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error)
		NodeEvent(machine, event string, raw json.RawMessage) bool
	}

	mu             sync.Mutex
	withdrawn      []string     // the ids the node withdrew
	withdrawnTimes []cardCancel // the (id, created_at) pairs the node withdrew
}

type cardCancel struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
}

// cardAsk is one interaction.create at the hub, which answers it when the test does.
type cardAsk struct {
	proto.Interaction
	answer chan proto.Resolution
}

func newCardNode(t *testing.T) *cardNode {
	home, err := os.MkdirTemp("", "rc") // a socket's path is short; what the node still writes as it ends may stay
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock"))
	c := &cardNode{t: t, home: home, cfg: node.DefaultLocalConfig(), asks: make(chan cardAsk, 8)}
	t.Cleanup(func() {
		if c.stop != nil {
			c.stop()
		}
	})
	return c
}

// start runs a node, connected to the hub.
func (c *cardNode) start() {
	c.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	transport, err := node.OpenResidentTransport(ctx, c.cfg)
	if err != nil {
		cancel()
		c.t.Fatal(err)
	}
	hubs, ended := make(chan net.Conn, 2), make(chan struct{})
	rh := node.NewRuntimeHost("test", c.cfg.DataDir, c.cfg.RuntimePath)
	go func() {
		defer close(ended)
		_ = node.AttachWithTransport(ctx, func() (*node.Node, error) { return node.New("test") }, hubs, rh, transport)
	}()
	c.hubs = hubs
	c.stop = func() {
		cancel()
		<-ended
		transport.Close()
		c.stop = nil
	}
	c.connectHub()
}

// connectHub gives the node a hub connection, as a hub that started does.
func (c *cardNode) connectHub() {
	c.t.Helper()
	hubEnd, nodeEnd := net.Pipe()
	hub, manager := rpc.New("hub", hubEnd), c.manager
	hub.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			return map[string]any{"sessions": map[string]any{}}, nil
		case "interaction.create":
			if manager != nil {
				res, _, err := manager.NodeRequest(ctx, cardMachine, method, params)
				return res, err
			}
			ask := cardAsk{answer: make(chan proto.Resolution, 1)}
			_ = json.Unmarshal(params, &struct {
				Interaction *proto.Interaction `json:"interaction"`
			}{&ask.Interaction})
			c.asks <- ask
			select {
			case res := <-ask.answer:
				return res, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return map[string]any{}, nil
	}
	hub.OnEvent = func(event string, params json.RawMessage) {
		if manager != nil {
			manager.NodeEvent(cardMachine, event, params)
		}
		if event == "interaction.cancel" {
			var p cardCancel
			_ = json.Unmarshal(params, &p)
			c.mu.Lock()
			c.withdrawn = append(c.withdrawn, p.ID)
			c.withdrawnTimes = append(c.withdrawnTimes, p)
			c.mu.Unlock()
		}
	}
	ended := make(chan struct{})
	go func() { defer close(ended); _ = hub.Serve(context.Background(), hubEnd) }()
	c.hubs <- nodeEnd
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := hub.Call(ctx, "node.info", map[string]any{}, nil); err != nil {
		c.t.Fatalf("node.info: %v", err)
	}
	c.dropHub = func() { _ = hubEnd.Close(); <-ended }
}

// withdrew are the cards the node has withdrawn so far.
func (c *cardNode) withdrew() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.withdrawn...)
}

func (c *cardNode) withdrewOccurrences() []cardCancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]cardCancel(nil), c.withdrawnTimes...)
}

func (c *cardNode) until(what string, ok func() bool) {
	c.t.Helper()
	for late := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) { // sleep-ok: a poll interval
		if time.Now().After(late) {
			c.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// remembers waits until the node keeps the times of n cards for the next one: those that wait.
func (c *cardNode) remembers(n int) {
	c.t.Helper()
	c.until(fmt.Sprintf("the node to remember %d cards", n), func() bool {
		var kept map[string]time.Time
		raw, err := os.ReadFile(filepath.Join(c.cfg.DataDir, "run", "runtime-cards.json"))
		return err == nil && json.Unmarshal(raw, &kept) == nil && len(kept) == n
	})
}

// cardRuntime is a runtime connected to the node, with one session.
type cardRuntime struct {
	t    *testing.T
	peer *rpc.Peer
	conn net.Conn
}

const cardSession, cardMachine = "session-7", "server"

func (c *cardNode) runtime() *cardRuntime {
	c.t.Helper()
	conn := dialRuntimeSocket(c.t, c.cfg.RuntimePath)
	r := &cardRuntime{t: c.t, peer: rpc.New("rt", conn), conn: conn}
	r.peer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	go func() { _ = r.peer.Serve(context.Background(), conn) }()
	c.t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := r.peer.Call(ctx, "runtime.hello", map[string]any{"runtime": "example", "agent": "example", "name": "Example",
		"caps": map[string]any{"send": true}}, nil); err != nil {
		c.t.Fatalf("runtime.hello: %v", err)
	}
	_ = r.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": cardSession, "title": "build"}}})
	return r
}

// cardEnd is how an ask of a runtime ended.
type cardEnd struct {
	res proto.Resolution
	err error
}

// ask asks for card, a permission unless it says otherwise.
func (r *cardRuntime) ask(card map[string]any) <-chan cardEnd {
	ix := map[string]any{"kind": "permission", "session_id": cardSession, "tool_name": "shell", "tool_input": map[string]any{"command": "make"}}
	for k, v := range card {
		ix[k] = v
	}
	end := make(chan cardEnd, 1)
	go func() {
		var e cardEnd
		e.err = r.peer.Call(context.Background(), "interaction.create", map[string]any{"interaction": ix}, &e.res)
		end <- e
	}()
	return end
}

func wait[T any](t *testing.T, what string, from <-chan T) T {
	t.Helper()
	select {
	case v := <-from:
		return v
	case <-time.After(20 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// A card that waits comes through a restart of the hub, of the node, and of both, as in an update of one computer: the
// runtime asks again under the same id, and the hub is asked for the card it has, by its id and its creation time. The
// node withdraws nothing as it stops. The answer then reaches the runtime, and what it asks for after that is another
// card.
func TestRuntimeCardComesThroughRestarts(t *testing.T) {
	restartHub := func(c *cardNode) { c.dropHub(); c.connectHub() }
	restartNode := func(c *cardNode) { c.stop(); c.start() }
	for _, tc := range []struct {
		name    string
		restart func(c *cardNode)
		card    map[string]any
	}{
		{"the hub", restartHub, map[string]any{"id": "example-0123456789abcdef"}},
		{"the node", restartNode, map[string]any{"id": "example-0123456789abcdef"}},
		{"the hub and then the node", func(c *cardNode) { restartHub(c); restartNode(c) }, map[string]any{"id": "example-0123456789abcdef"}},
		{"the node, twice", func(c *cardNode) { restartNode(c); restartNode(c) }, map[string]any{"id": "example-0123456789abcdef"}},
		{"the node, a card known by its tool call", restartNode, map[string]any{"tool_use_id": "call_9"}},
		{"the node, a question", restartNode, map[string]any{"id": "example-0123456789abcdef", "kind": "question", "tool_name": "", "tool_input": nil,
			"questions": []map[string]any{{"question": "Which first?", "options": []map[string]any{{"label": "Front end"}, {"label": "Not now"}}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCardNode(t)
			c.start()
			r := c.runtime()
			cut := r.ask(tc.card)
			first := wait(t, "the card", c.asks)
			if !first.Resumable || first.CreatedAt.IsZero() {
				t.Fatalf("the card: %+v", first.Interaction)
			}
			tc.restart(c)
			end := wait(t, "the cut ask to end", cut)
			var re *rpc.Error
			if end.err == nil || errors.As(end.err, &re) && re.Code != "node_gone" {
				t.Fatalf("the cut ask ended with %+v, %v; want one the runtime asks again after", end.res, end.err)
			}
			if tc.name != "the hub" {
				r = c.runtime()
			}
			asked := r.ask(tc.card)
			again := wait(t, "the card asked for again", c.asks)
			if again.ID != first.ID || !again.CreatedAt.Equal(first.CreatedAt) {
				t.Fatalf("asked again as %s of %s, want the card %s of %s", again.ID, again.CreatedAt, first.ID, first.CreatedAt)
			}
			again.answer <- proto.Resolution{Allow: proto.Bool(true)}
			if end := wait(t, "the answer", asked); end.err != nil || end.res.Allow == nil || !*end.res.Allow {
				t.Fatalf("the runtime got %+v, %v", end.res, end.err)
			}
			c.remembers(0)
			r.ask(tc.card)
			if next := wait(t, "the next card", c.asks); !next.CreatedAt.After(first.CreatedAt) {
				t.Fatalf("a request after the answer has the time of the answered one, %s", next.CreatedAt)
			}
			c.stop()
			c.dropHub()
			if got := c.withdrew(); len(got) > 0 {
				t.Fatalf("the node withdrew %v", got)
			}
		})
	}
}

// A runtime that asks for something else under an id that still waits asks for another card, after a restart too.
func TestRuntimeCardUnderAnOldIDIsAnother(t *testing.T) {
	c := newCardNode(t)
	c.start()
	card := func(command string) map[string]any {
		return map[string]any{"id": "example-0123456789abcdef", "tool_input": map[string]any{"command": command}}
	}
	c.runtime().ask(card("make"))
	first := wait(t, "the card", c.asks)
	c.stop()
	c.start()
	r := c.runtime()
	r.ask(card("make deploy"))
	if other := wait(t, "the other card", c.asks); !other.CreatedAt.After(first.CreatedAt) {
		t.Fatalf("another request has the time of the first, %s", other.CreatedAt)
	}
	r.ask(card("make"))
	if again := wait(t, "the first card again", c.asks); !again.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("the first request asked again has %s, want %s", again.CreatedAt, first.CreatedAt)
	}
	c.remembers(2)
}

// Two requests under the same id that differ only in Interaction.Fields get distinct creation times across a restart.
func TestRuntimeCardUnderAnOldIDWithDifferentFieldsIsAnother(t *testing.T) {
	c := newCardNode(t)
	c.start()
	card := func(secret bool) map[string]any {
		return map[string]any{
			"id":     "example-0123456789abcdef",
			"fields": []proto.Field{{Key: "token", Label: "API token", Secret: secret}},
		}
	}
	c.runtime().ask(card(true))
	first := wait(t, "the first card", c.asks)
	c.stop()
	c.start()
	r := c.runtime()
	r.ask(card(false))
	if other := wait(t, "the card with different fields", c.asks); !other.CreatedAt.After(first.CreatedAt) {
		t.Fatalf("request with different fields got the first card's time %s", other.CreatedAt)
	}
	r.ask(card(true))
	if again := wait(t, "the first card again", c.asks); !again.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("the first request asked again has %s, want %s", again.CreatedAt, first.CreatedAt)
	}
	c.remembers(2)
}

// A cut-off request that is later settled locally by runtimeAsk without calling hooks.Authorize withdraws the previous
// hub occurrence and drops its kept time so a subsequent request under the same id gets a fresh creation time.
func TestRuntimeCardLocalExitDropsKeptTime(t *testing.T) {
	c := newCardNode(t)
	c.start()
	base := map[string]any{"id": "example-0123456789abcdef"}
	c.runtime().ask(base)
	first := wait(t, "the first card", c.asks)
	c.remembers(1)
	c.stop()
	c.start()
	r := c.runtime()
	// ContinueApprovalID makes runtimeAsk dismiss the request locally without reaching hooks.Authorize.
	local := map[string]any{"id": "example-0123456789abcdef", "continue_approval_id": "appr-local"}
	if end := wait(t, "local dismissal", r.ask(local)); end.err != nil || !end.res.Dismiss {
		t.Fatalf("local runtimeAsk = (%+v, %v), want Dismiss=true", end.res, end.err)
	}
	c.until("the first card to be withdrawn", func() bool {
		return slices.ContainsFunc(c.withdrewOccurrences(), func(w cardCancel) bool {
			return w.ID == first.ID && w.CreatedAt.Equal(first.CreatedAt)
		})
	})
	c.remembers(0)
	r.ask(base)
	if next := wait(t, "the next card", c.asks); !next.CreatedAt.After(first.CreatedAt) {
		t.Fatalf("request after local settlement got stale creation time %s (first %s)", next.CreatedAt, first.CreatedAt)
	}
}

// A card its runtime gives up is withdrawn and forgotten.
func TestRuntimeCardGivenUpIsWithdrawn(t *testing.T) {
	c := newCardNode(t)
	c.start()
	r := c.runtime()
	card := map[string]any{"id": "example-0123456789abcdef"}
	r.ask(card)
	first := wait(t, "the card", c.asks)
	_ = r.conn.Close()
	c.until("the card to be withdrawn", func() bool { return slices.Equal(c.withdrew(), []string{first.ID}) })
	c.remembers(0)
	c.runtime().ask(card)
	if next := wait(t, "the next card", c.asks); !next.CreatedAt.After(first.CreatedAt) {
		t.Fatalf("a card asked for after it was given up has its time, %s", next.CreatedAt)
	}
}

// A node that stops leaves the cards that wait on it up, whoever asked: a runtime, or a hook of Claude Code's. It did
// withdraw them now and then, when their asks ended before its hub connection did, so this is tried a few times.
func TestStoppingNodeWithdrawsNoCard(t *testing.T) {
	c := newCardNode(t)
	for round := range 8 {
		c.start()
		c.runtime().ask(map[string]any{"id": "example-0123456789abcdef"})
		wait(t, "the runtime's card", c.asks)
		input, _ := json.Marshal(map[string]any{"session_id": "0198aaaa-0000-7000-8000-000000000001", "hook_event_name": "PermissionRequest",
			"tool_name": "Bash", "tool_input": map[string]any{"command": "make"}, "cwd": c.home})
		go func() {
			_, _ = nodeclient.DialAt(context.Background(), c.cfg.HookPath, nodeclient.Request{Kind: "hook", Input: input, Attempt: nodeclient.NewAttempt()})
		}()
		wait(t, "the hook's card", c.asks)
		c.stop()
		c.dropHub()
		if got := c.withdrew(); len(got) > 0 {
			t.Fatalf("stopping for the %d. time, the node withdrew %v", round+1, got)
		}
	}
}
