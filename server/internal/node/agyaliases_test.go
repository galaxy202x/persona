//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// An agy conversation keeps the ids it was listed under (#14395): while a pane shows it, the pane's row names the
// companion's id for it; once the pane is gone, the companion's row names the pane's; another pane's row names both.
// A pane that runs another conversation now is that one's row, and a pane listed beside the companion's row (agy quit
// in it) is named by neither.
func TestAgyConversationAliases(t *testing.T) {
	n, herdr, home := herdrNode(t)
	const (
		convRow    = "agy-" + agyTestID
		otherRow   = "agy-" + agyOtherTestID
		secondPane = "w1:p2"
		secondRow  = "agy-w1-p2"
	)
	n.runtimes = newRuntimeRegistry()
	runtime := n.runtimes.add(nil)
	runtime.ready, runtime.hello.Runtime = true, agyAgent
	n.runtimes.setSessions(runtime, []proto.Session{
		{SessionID: convRow, Agent: agyAgent, Cwd: home, Status: proto.StatusIdle, Title: "Release notes"},
		{SessionID: otherRow, Agent: agyAgent, Cwd: home, Status: proto.StatusIdle, Title: "Login page"},
	})
	stopped := func(pane, id string) any {
		a := agyTestAgent(pane, home, id)
		a["agent_status"] = proto.StatusOffline
		return a
	}
	for _, step := range []struct {
		name   string
		agents []any
		want   map[string][]string
	}{
		{"a pane shows it", []any{agyTestAgent(agyTestPane, home, agyTestID)},
			map[string][]string{agyTestRow: {convRow}, otherRow: nil}},
		{"the pane closed", nil,
			map[string][]string{convRow: {agyTestRow}, otherRow: nil}},
		{"another pane shows it", []any{agyTestAgent(secondPane, home, agyTestID)},
			map[string][]string{secondRow: {convRow, agyTestRow}, otherRow: nil}},
		{"the first pane runs another conversation", []any{agyTestAgent(agyTestPane, home, agyOtherTestID), agyTestAgent(secondPane, home, agyTestID)},
			map[string][]string{agyTestRow: {otherRow}, secondRow: {convRow}}},
		{"agy quit in the second pane", []any{stopped(secondPane, agyTestID)},
			map[string][]string{secondRow: nil, convRow: nil, otherRow: {agyTestRow}}},
	} {
		herdr.reply("session.snapshot", snapshot(nil, nil, step.agents, nil))
		got := map[string][]string{}
		for _, row := range listSessions(t, n) {
			if row.Agent == agyAgent {
				got[row.SessionID] = row.Aliases()
			}
		}
		if !maps.EqualFunc(got, step.want, slices.Equal) {
			t.Fatalf("%s: aliases %v, want %v", step.name, got, step.want)
		}
	}
}

// Once a herdr agy pane closes, requests still addressing its pane-derived placeholder id (agy-w1-p1) resolve on the
// node to the companion's agy-<conversation> row for reads and sends, without letting session.close archive it.
func TestAgyGonePanePlaceholderResolvesToCompanion(t *testing.T) {
	n, herdr, home := herdrNode(t)
	convRow := "agy-" + agyTestID

	nodeSide, compSide := net.Pipe()
	t.Cleanup(func() { _ = nodeSide.Close(); _ = compSide.Close() })
	var mu sync.Mutex
	var calls []string
	compPeer := rpc.New("comp", compSide)
	compPeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		calls = append(calls, method+":"+p.SessionID)
		mu.Unlock()
		if p.SessionID != convRow {
			return nil, &rpc.Error{Code: codeNotFound, Message: "unknown session"}
		}
		switch method {
		case "session.items":
			return map[string]any{
				"items":    []proto.Item{{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "Companion reply"}},
				"has_more": false, "history": "comp-h1", "to_seq": 1,
			}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	nodePeer := rpc.New("node", nodeSide)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = compPeer.Serve(ctx, compSide) }()
	go func() { _ = nodePeer.Serve(ctx, nodeSide) }()

	n.runtimes = newRuntimeRegistry()
	companion := n.runtimes.add(nodePeer)
	hello := runtimeHello{Runtime: agyAgent, Agent: agyAgent, Name: "Antigravity"}
	hello.Caps.Send, hello.Caps.Close = true, true
	if _, _, err := n.runtimes.registerHello(companion, hello, nil, nil); err != nil {
		t.Fatal(err)
	}
	n.runtimes.setSessions(companion, []proto.Session{
		{SessionID: convRow, Agent: agyAgent, Cwd: home, Status: proto.StatusDone, Title: "Done work"},
	})

	// Pane runs the conversation first so the node remembers agy-w1-p1 -> agyTestID.
	herdr.reply("session.snapshot", snapshot(nil, nil, []any{agyTestAgent(agyTestPane, home, agyTestID)}, nil))
	_ = listSessions(t, n)

	// Pane closes: herdr reports no agents; only the companion row remains.
	herdr.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	_ = listSessions(t, n)

	// session.items and session.send using the placeholder id resolve to agy-<conversation>.
	res, err := request(t, n, "session.items", map[string]any{"session_id": agyTestRow, "turns": 1})
	if err != nil {
		t.Fatalf("session.items on gone pane placeholder: %v", err)
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	raw, _ := json.Marshal(res)
	if err := json.Unmarshal(raw, &page); err != nil || len(page.Items) != 1 || page.Items[0].Text != "Companion reply" {
		t.Fatalf("session.items response = %s, want Companion reply", raw)
	}
	if _, err := request(t, n, "session.send", map[string]any{"session_id": agyTestRow, "text": "follow up"}); err != nil {
		t.Fatalf("session.send on gone pane placeholder: %v", err)
	}
	// session.close on the already-gone placeholder must not close/archive the companion conversation.
	_, _ = request(t, n, "session.close", map[string]any{"session_id": agyTestRow})

	mu.Lock()
	got := slices.Clone(calls)
	mu.Unlock()
	if !slices.Contains(got, "session.items:"+convRow) || !slices.Contains(got, "session.send:"+convRow) {
		t.Fatalf("companion calls = %v, want items & send routed to %s", got, convRow)
	}
	if slices.Contains(got, "session.close:"+convRow) {
		t.Fatalf("session.close on gone placeholder closed companion session: %v", got)
	}
}
