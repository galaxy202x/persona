package node

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLocalHelloDefersOnlyNegotiatedClaudeVersion(t *testing.T) {
	n, _ := testNode(t)
	old := claudeVersionOf
	defer func() { claudeVersionOf = old }()
	calls := 0
	claudeVersionOf = func(context.Context) string { calls++; return "2.1.320" }
	ask := func(raw string) proto.NodeInfo {
		t.Helper()
		v, err := n.handle(t.Context(), "node.info", json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		return v.(proto.NodeInfo)
	}
	const feature = "deferred_claude_version_v1"
	first := ask(`{"manager_features":["deferred_claude_version_v1"]}`)
	if calls != 0 || first.ClaudeVersion != "" || !slices.Contains(first.Capabilities, feature) || first.Protocol == 0 {
		t.Fatalf("handshake ran %d shell probes or failed to negotiate", calls)
	}
	second := ask(`{"claude_version_only":true}`)
	if calls != 1 || second.ClaudeVersion != "2.1.320" || second.Hostname != "" || n.claudeV.cached() != second.ClaudeVersion {
		t.Fatalf("version refresh: calls=%d version=%q", calls, second.ClaudeVersion)
	}
	ordinary := ask("{}")
	if calls != 2 || ordinary.ClaudeVersion != "2.1.320" || slices.Contains(ordinary.Capabilities, feature) {
		t.Fatal("ordinary handshake changed")
	}
}
