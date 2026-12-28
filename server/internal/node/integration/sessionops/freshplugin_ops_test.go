package sessionops_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// sessionStart is the manager's start request; the other operation names have constants in the send/interrupt/close
// tests.
const sessionStart = "session.start"

// freshPlugin is a plugin whose name the node has never heard of. It declares exactly the four session operations and
// answers a start with the session it was asked for. A close answers with closeErr when that is set.
func freshPlugin(id string, closeErr error) plugin {
	p := plugin{id: id, caps: map[string]bool{"start": true, "send": true, "interrupt": true, "close": true}}
	p.answer = func(c *pluginConn, method string, raw json.RawMessage) (any, error) {
		switch method {
		case sessionStart:
			var in struct {
				SessionID string `json:"session_id"`
				Cwd       string `json:"cwd"`
			}
			_ = json.Unmarshal(raw, &in)
			return map[string]any{"session": map[string]any{
				"session_id": in.SessionID, "cwd": in.Cwd, "status": proto.StatusIdle,
			}}, nil
		case closing:
			if closeErr != nil {
				return nil, closeErr
			}
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	return p
}

// expectCalls fails unless the connection was sent method exactly n times.
func expectCalls(t *testing.T, c *pluginConn, method string, n int) {
	t.Helper()
	if got := len(c.asked(method)); got != n {
		t.Errorf("%s was sent %s %d time(s), want %d: %v", c.id, method, got, n, c.asked(method))
	}
}

// expectParams fails unless call index (0-based) carries every named field with the given value. The request's other
// fields are not compared byte for byte: field shapes are pinned in the dedicated send/close field tests.
func expectParams(t *testing.T, c *pluginConn, method string, index int, want map[string]string) {
	t.Helper()
	calls := c.asked(method)
	if index >= len(calls) {
		t.Fatalf("%s received no %s #%d; got %v", c.id, method, index+1, calls)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(calls[index]), &got); err != nil {
		t.Fatalf("%s %s #%d is not JSON: %v", c.id, method, index+1, err)
	}
	for key, wantValue := range want {
		if have, _ := got[key].(string); have != wantValue {
			t.Errorf("%s %s #%d field %q = %q, want %q (request: %s)",
				c.id, method, index+1, key, have, wantValue, calls[index])
		}
	}
}

// expectExactly fails unless the connection was sent precisely the named methods the given number of times and no
// other method at all.
func expectExactly(t *testing.T, c *pluginConn, want map[string]int) {
	t.Helper()
	c.mu.Lock()
	got := maps.Clone(c.got)
	c.mu.Unlock()
	if len(got) != len(want) {
		t.Errorf("%s was sent methods %v, want exactly %v", c.id, got, want)
	}
	for method, n := range want {
		if len(got[method]) != n {
			t.Errorf("%s was sent %s %d time(s), want %d (all: %v)",
				c.id, method, len(got[method]), n, got)
		}
	}
}

// startedID reads the session id and agent from a session.start result the manager received.
func startedID(t *testing.T, got reply) (string, string) {
	t.Helper()
	var out struct {
		Session struct {
			SessionID string `json:"session_id"`
			Agent     string `json:"agent"`
		} `json:"session"`
	}
	if err := json.Unmarshal([]byte(got.result), &out); err != nil {
		t.Fatalf("session.start result is not a session row: %+v: %v", got, err)
	}
	return out.Session.SessionID, out.Session.Agent
}

// A brand-new plugin connects, starts a session through the manager entry, sends, interrupts, sends again and closes,
// on both a standalone node and a resident one. A second plugin declaring the same capabilities is connected throughout
// and receives no request about the session. Nothing in the node root names the new plugin: the name is only in this
// test.
func TestFreshPluginRunsAllFourOperations(t *testing.T) {
	const (
		sessionID = "aaaaaaaa-0000-4000-8000-0000000000f1"
		owner     = "glimmerfin"
		bystander = "mossdrift"
		otherID   = "bbbbbbbb-0000-4000-8000-0000000000f2"
	)
	eachMode(t, func(t *testing.T, n *testNode) {
		pluginDir := n.t.TempDir()
		own := n.connect(freshPlugin(owner, nil))
		other := n.connect(freshPlugin(bystander, nil))
		// The bystander lists its own session first so the node's runtime inventory is complete immediately; an
		// unlisted runtime makes the node wait for a rescan, which this test must not depend on.
		other.list(otherID)

		started := n.ask(sessionStart, "", map[string]any{
			"session_id": sessionID, "cwd": pluginDir, "launcher": owner,
		})
		if id, agent := startedID(t, started); id != sessionID || agent != owner {
			t.Fatalf("manager read start for %q/%q, want %q/%q: %+v", id, agent, sessionID, owner, started)
		}
		expectParams(t, own, sessionStart, 0, map[string]string{
			"session_id": sessionID, "launcher": owner, "cwd": pluginDir,
		})

		// The plugin reports the session working; that list is also what makes the manager see it.
		own.list(sessionID)
		n.untilRow("the started session in the list", sessionID, func(s proto.Session) bool {
			return s.Agent == owner && s.SessionID == sessionID
		})

		read(t, n.ask(send, sessionID, map[string]any{"text": "hello one", "client_msg_id": "m-1"}), delivered)
		expectParams(t, own, send, 0, map[string]string{
			"session_id": sessionID, "text": "hello one", "client_msg_id": "m-1",
		})

		read(t, n.ask(interrupt, sessionID, nil), cancelling)
		expectParams(t, own, interrupt, 0, map[string]string{
			"session_id": sessionID, "source": "rpc_interrupt", "reason": "interrupt",
		})

		read(t, n.ask(send, sessionID, map[string]any{"text": "hello two", "client_msg_id": "m-2"}), delivered)
		expectParams(t, own, send, 1, map[string]string{
			"session_id": sessionID, "text": "hello two", "client_msg_id": "m-2",
		})

		read(t, n.ask(closing, sessionID, nil), delivered)
		expectParams(t, own, closing, 0, map[string]string{
			"session_id": sessionID, "source": "session_close", "reason": "close",
		})
		n.leaves(sessionID)

		// The owner got exactly the four operations, each the expected number of times.
		expectExactly(t, own, map[string]int{
			sessionStart: 1, send: 2, interrupt: 1, closing: 1,
		})
		// The second plugin heard nothing at all, including the start.
		other.mu.Lock()
		otherMethods := maps.Clone(other.got)
		other.mu.Unlock()
		if len(otherMethods) != 0 {
			t.Errorf("the second plugin %s received %v, want no request for this session", bystander, otherMethods)
		}
	})
}

// A close the plugin refuses does not end the session in the manager's list. The error reaches the manager unchanged and
// the close request is delivered once.
func TestFreshPluginFailedCloseKeepsSessionListed(t *testing.T) {
	const sessionID = "aaaaaaaa-0000-4000-8000-0000000000f3"
	eachMode(t, func(t *testing.T, n *testNode) {
		own := n.connect(freshPlugin("glimmerfin", errBusy))
		n.must(sessionStart, map[string]any{
			"session_id": sessionID, "cwd": n.t.TempDir(), "launcher": "glimmerfin",
		})
		own.list(sessionID)

		read(t, n.ask(closing, sessionID, nil), reply{
			code: "busy", message: "not now", data: `{"retry":true}`,
		})
		expectCalls(t, own, closing, 1)
		n.stays(sessionID)
	})
}

// No non-test file of the node root names either fresh plugin: connecting them needs no per-name special case. The
// search walks the node directory from this package (the test process's working directory) instead of adding a tool
// or register.
func TestFreshPluginNameIsNotInNodeProductCode(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	nodeRoot := filepath.Join(wd, "..", "..")
	if filepath.Base(nodeRoot) != "node" {
		t.Fatalf("resolved node root is %q, want a directory named node", nodeRoot)
	}
	names := []string{"glimmerfin", "mossdrift"}
	err = filepath.WalkDir(nodeRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, name := range names {
			if bytes.Contains(body, []byte(name)) {
				t.Errorf("node product file %s names %q; a plugin needs no special case", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
