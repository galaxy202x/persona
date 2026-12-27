//go:build !windows

package openingfreezetest_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/rpc"
)

const busySession = "fixture-agy-21111111-2222-4333-8444-555555555555"

// openingSend is what a runtime is told of a conversation's opening with a message.
type openingSend struct {
	Policy  string `json:"supervision_instructions"`
	Opening struct {
		Revision   int64    `json:"revision"`
		HideSkills []string `json:"hide_skills"`
	} `json:"opening"`
}

// relay forwards each socket "<target>.relay" to its target until it is killed. The node takes no connection from its own
// process, this one, for a runtime's; from here one is.
func relay(targets []string) int {
	for _, target := range targets {
		l, err := net.Listen("unix", target+".relay")
		if err != nil {
			return 1
		}
		go func() {
			for {
				in, err := l.Accept()
				if err != nil {
					return
				}
				out, err := net.Dial("unix", target)
				if err != nil {
					_ = in.Close()
					continue
				}
				forward := func(to, from net.Conn) {
					_, _ = io.Copy(to, from)
					_ = to.Close()
					_ = from.Close()
				}
				go forward(out, in)
				go forward(in, out)
			}
		}()
	}
	select {}
}

// busyRuntime is a runtime that refuses, as busy and undelivered, a later revision than refuseAfter.
type busyRuntime struct {
	h    *nodeHarness
	cwd  string
	peer *rpc.Peer

	mu          sync.Mutex
	sends       []openingSend
	refuseAfter int64
}

func startBusyRuntime(t *testing.T, h *nodeHarness, cwd string) *busyRuntime {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "relay", h.cfg.RuntimePath, h.cfg.HookPath)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var conn net.Conn
	waitUntil(t, 10*time.Second, "the relay", func() bool {
		if _, err := os.Stat(h.cfg.HookPath + ".relay"); err != nil {
			return false
		}
		conn, err = net.Dial("unix", h.cfg.RuntimePath+".relay")
		return err == nil
	})
	t.Cleanup(func() { _ = conn.Close() })
	r := &busyRuntime{h: h, cwd: cwd, peer: rpc.New("fixture-agy", conn)}
	r.peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": map[string]any{"session_id": busySession, "cwd": cwd, "status": "idle"}}, nil
		case "session.send":
			var sent openingSend
			if err := json.Unmarshal(params, &sent); err != nil {
				return nil, err
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			r.sends = append(r.sends, sent)
			if r.refuseAfter > 0 && sent.Opening.Revision > r.refuseAfter {
				return nil, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}
			}
		}
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = r.peer.Serve(t.Context(), conn) }()
	if err := r.peer.Call(t.Context(), "runtime.hello", map[string]any{
		"runtime": "fixture-agy", "agent": "agy", "name": "Antigravity", "version": "1.0.0", "protocol": 1, "launcher": "fixture-agy",
		"launchers": []map[string]any{{"name": "fixture-agy", "agent": "agy"}},
		"caps":      map[string]any{"start": true, "send": true, "interrupt": true, "assistant": true, "supervision_policy": true, "opening_record": true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	return r
}

// status reports the conversation's row and waits until the node shows it.
func (r *busyRuntime) status(status string) {
	r.h.t.Helper()
	_ = r.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": busySession, "cwd": r.cwd, "status": status}}})
	waitUntil(r.h.t, 10*time.Second, "row "+status, func() bool {
		var reply struct {
			Sessions []struct {
				SessionID string `json:"session_id"`
				Status    string `json:"status"`
			} `json:"sessions"`
		}
		if r.h.call("sessions.list", struct{}{}, &reply) != nil {
			return false
		}
		for _, s := range reply.Sessions {
			if s.SessionID == busySession {
				return s.Status == status
			}
		}
		return false
	})
}

// send sends one message and returns what reached the runtime for it, refused attempts included.
func (r *busyRuntime) send(session string, refuseAfter int64) []openingSend {
	r.h.t.Helper()
	r.mu.Lock()
	r.sends, r.refuseAfter = nil, refuseAfter
	r.mu.Unlock()
	params := map[string]any{"launcher": "fixture-agy", "cwd": r.cwd, "text": "Hello", "supervision_instructions": "Policy", "supervision_role": "main"}
	if session != "" {
		params["session_id"] = session
	}
	r.h.mustCall("assistant.send", params, nil)
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]openingSend(nil), r.sends...)
}

// offerTools asks the node, as an MCP server of the runtime's, which list to advertise when the catalog now is offered.
func (r *busyRuntime) offerTools(offered string) assistantwire.MCPOpeningList {
	r.h.t.Helper()
	conn, err := net.DialTimeout("unix", r.h.cfg.HookPath+".relay", 5*time.Second)
	if err != nil {
		r.h.t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := json.NewEncoder(conn).Encode(map[string]any{"kind": "mcp.opening_list", "assistant": true, "session_id": busySession,
		"input": assistantwire.MCPOpeningList{List: offered}}); err != nil {
		r.h.t.Fatal(err)
	}
	var reply assistantwire.MCPOpeningList
	if err := json.NewDecoder(conn).Decode(&reply); err != nil {
		r.h.t.Fatal(err)
	}
	return reply
}

// After a compaction only the tools or the skills changed. A runtime that is still busy gets the message again on the
// stored lists and revision, and the next idle message takes the current ones.
func TestBusyRefusalKeepsTheStoredLists(t *testing.T) {
	for _, changed := range []string{"tools", "skills"} {
		for _, status := range []string{"idle", "working"} {
			t.Run(changed+"/"+status, func(t *testing.T) {
				home, _ := listFixture(t, "ot-busy-")
				cwd := identity.AssistantDir(home)
				skill := func(description string) {
					t.Helper()
					dir := filepath.Join(cwd, ".agents", "skills", "alpha")
					if err := os.MkdirAll(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: alpha\ndescription: "+description+"\n---\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				store := newHubStore()
				h := startNodeHarness(t, store, true, nil)
				h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": "# Prompt\n"}, nil)
				r := startBusyRuntime(t, h, cwd)
				// stored waits for the record as the hub has it.
				stored := func(what string, want ...string) {
					t.Helper()
					waitUntil(t, 10*time.Second, what, func() bool {
						state := string(store.getState(busySession))
						for _, part := range want {
							if !strings.Contains(state, part) {
								return false
							}
						}
						return true
					})
				}

				skill("First")
				first := r.send("", 0)[0]
				if !strings.Contains(first.Policy, "): First") || first.Opening.Revision == 0 || len(first.Opening.HideSkills) == 0 {
					t.Fatalf("the first message: %+v", first)
				}
				r.status("idle")
				if got := r.offerTools("tools one"); got.List != "tools one" || !got.Pinned {
					t.Fatalf("the first list: %+v", got)
				}
				stored("the first tool list", `"tools one"`)
				h.mustCall("assistant.compact", map[string]any{"session_id": busySession}, nil)
				stored("needs_refresh", `"needs_refresh":true`)
				r.status("working") // the compaction's own turn
				r.status("idle")
				h.waitIdle(busySession)
				if changed == "skills" {
					skill("Second")
				}

				r.status(status)
				got := r.send(busySession, first.Opening.Revision)
				if status == "idle" { // a stale row: the runtime is the one to say it is busy
					if len(got) != 2 || got[0].Opening.Revision <= first.Opening.Revision || strings.Contains(got[0].Policy, "): Second") != (changed == "skills") {
						t.Fatalf("the refused send: %+v", got)
					}
					got = got[1:]
				}
				if len(got) != 1 || !reflect.DeepEqual(got[0], first) {
					t.Fatalf("while busy: %+v\nwant %+v", got, first)
				}
				// Its MCP servers may start again before the turn ends.
				if got := r.offerTools("tools two"); got.List != "tools one" || !got.Pinned {
					t.Fatalf("the list while busy: %+v", got)
				}
				stored("the record as it was", `"needs_refresh":true`, `"tools one"`, "): First")

				r.status("idle")
				got = r.send(busySession, 0)
				if len(got) != 1 || got[0].Opening.Revision <= first.Opening.Revision || strings.Contains(got[0].Policy, "): Second") != (changed == "skills") {
					t.Fatalf("once idle: %+v", got)
				}
				if got := r.offerTools("tools two"); got.List != "tools two" || !got.Pinned {
					t.Fatalf("the list once idle: %+v", got)
				}
				stored("the new tool list", `"tools two"`)
				if strings.Contains(string(store.getState(busySession)), `"needs_refresh":true`) {
					t.Fatal("the record still waits for a refresh")
				}
			})
		}
	}
}
