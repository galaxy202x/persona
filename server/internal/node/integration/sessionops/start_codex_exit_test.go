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

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const (
	conversationThread = "019a1930-7e92-7073-9bb8-d2ad3126f329"
	conversationHome   = "PERSONA_TEST_CODEX_CONVERSATION" // set for the fake Codex: the home it opens its thread in
)

// TestFakeCodexConversation is no test: it is the Codex of a conversation, which opens its thread, says so in the file
// opened, and exits by itself once the file leave is there. Started again, it exits at once.
func TestFakeCodexConversation(t *testing.T) {
	home := os.Getenv(conversationHome)
	if home == "" {
		t.Skip("the helper of TestStartThatExitedLeavesTheProtectedRecord")
	}
	if _, err := os.Stat(filepath.Join(home, "opened")); err == nil {
		os.Exit(1)
	}
	in, out := bufio.NewScanner(os.Stdin), json.NewEncoder(os.Stdout)
	in.Buffer(nil, 1<<24)
	for in.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil || len(m.ID) == 0 {
			continue
		}
		result := map[string]any{}
		switch m.Method {
		case "initialize":
			result["codexHome"] = filepath.Join(home, ".codex")
		case "thread/start":
			result["thread"] = map[string]any{"id": conversationThread}
		}
		_ = out.Encode(map[string]any{"id": m.ID, "result": result})
		if m.Method == "thread/start" {
			_ = os.WriteFile(filepath.Join(home, "opened"), nil, 0o600)
			go func() {
				for {
					if _, err := os.Stat(filepath.Join(home, "leave")); err == nil {
						os.Exit(0)
					}
					time.Sleep(5 * time.Millisecond)
				}
			}()
		}
	}
}

// A main conversation's process that exits while the node still reads its opening tools never becomes the conversation's:
// its start, made with the boundary off, leaves alone what the process that has the conversation recorded as its write
// boundary. The next node protects the conversation by that record.
func TestStartThatExitedLeavesTheProtectedRecord(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		home := os.Getenv("HOME")
		t.Setenv("SHELL", "/bin/sh")
		t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
		bin := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		fakeexe.WriteMode(t, filepath.Join(bin, "codex"), fmt.Sprintf("#!/bin/sh\n%s='%s' exec '%s' -test.run='^TestFakeCodexConversation$'\n",
			conversationHome, home, os.Args[0]), 0o700)
		record := execpolicy.StartsPath(filepath.Dir(n.socket))
		n.restart(func(map[string]any) { // a node reads the record as it starts
			protected := fmt.Sprintf(`{"conversations":{%q:{"write_boundary":{"mode":"enforce"},"started_at":%q}}}`,
				conversationThread, time.Now().UTC().Format(time.RFC3339))
			if err := os.WriteFile(record, []byte(protected), 0o600); err != nil {
				t.Fatal(err)
			}
		})
		n.configure()
		exited := make(chan bool, 1)
		var once sync.Once
		n.mu.Lock()
		n.asked = func(method string) {
			if _, err := os.Stat(filepath.Join(home, "opened")); method != "mcp.tools" || err != nil {
				return
			}
			once.Do(func() { // the start waits for this answer
				_ = os.WriteFile(filepath.Join(home, "leave"), nil, 0o600)
				done := false
				for late := time.Now().Add(patience); !done && time.Now().Before(late); time.Sleep(5 * time.Millisecond) {
					// The last thing the node does about an exit is to clear the conversation's live text.
					done = slices.ContainsFunc(n.events("session.delta"), func(p string) bool { return strings.Contains(p, conversationThread) })
				}
				exited <- done
			})
		}
		n.mu.Unlock()
		got := n.call("assistant.send", map[string]any{"launcher": "codex", "cwd": filepath.Join(home, ".persona", "assistant"), "text": "hello",
			"is_main": true, "origin": "user", "origin_known": true})
		select {
		case ok := <-exited:
			if !ok {
				t.Fatalf("the node did not handle the exit: %+v", got)
			}
		default:
			t.Fatalf("the start did not reach its opening tools: %+v", got)
		}
		if raw, err := os.ReadFile(record); err != nil || !strings.Contains(string(raw), conversationThread) {
			t.Errorf("the exited process's start took the protected record away: %s %v", raw, err)
		}
	})
}
