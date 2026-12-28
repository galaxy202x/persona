package node

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// When a computer's shell defines another Claude launcher alias, mergeLaunchers omits plain "claude" from
// launchers.list. Verify that the node still recognizes and starts plain "claude" when the execution layer selects
// native:claude (following #4660's Agent-start fallback), without requiring zsh on the test host.
func TestPlainClaudeStartWhenOmittedFromLaunchersList(t *testing.T) {
	// The pre-start sign-in gate probes the selected Claude launcher. Pin a signed-in fake CLI so this
	// launcher-routing test stays independent of the developer machine's Claude login and config dir.
	useSignedInClaudeProbe(t)
	// Simulate shell output containing a custom Claude alias (ANTHROPIC_BASE_URL) and plain claude on PATH.
	parts := []string{
		"", // helper
		"work-claude\x1fANTHROPIC_BASE_URL=https://gw.example.com\x1fclaude\x1f", // aliases
		"",                      // codexPath
		"",                      // traexPath
		"",                      // ompPath
		"",                      // piPath
		"",                      // cursorPath
		"",                      // agyPath
		"work-claude",           // shellNames
		"",                      // pathVar
		"/usr/local/bin/claude", // claudePath
	}
	listed, _, _, _ := mergeLaunchers(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd)
	if !slices.ContainsFunc(listed, func(l proto.Launcher) bool { return l.Name == "work-claude" }) {
		t.Fatalf("mergeLaunchers omitted alias work-claude: %+v", listed)
	}
	if slices.ContainsFunc(listed, func(l proto.Launcher) bool { return l.Name == "claude" }) {
		t.Fatalf("expected mergeLaunchers to omit plain claude when another Claude alias exists: %+v", listed)
	}

	// Put only the alias (no plain "claude") in the node's launcher cache and start a session with launcher="claude".
	shellLaunchersOf(t, listed...)
	n, herdr, cwd := herdrNode(t)
	startHerdr(herdr, "w1:p2", proto.StatusUnknown)
	ctx := context.Background()

	if !n.knownLauncher(ctx, "claude") {
		t.Fatal("knownLauncher(claude) = false when launchers.list omits plain claude")
	}
	if !n.launcherListed(ctx, "claude") {
		t.Fatal("launcherListed(claude) = false when launchers.list omits plain claude")
	}
	if cmd := n.launcherCommand("claude"); cmd != "claude" {
		t.Fatalf("launcherCommand(claude) = %q, want claude", cmd)
	}

	raw, err := json.Marshal(map[string]any{
		"cwd":          cwd,
		"workspace_id": "w1",
		"launcher":     "claude",
		"agent_type":   "claude",
		"async":        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.handle(ctx, "session.start", raw); err != nil {
		t.Fatalf("session.start(claude) refused when launchers.list omits plain claude: %v", err)
	}
	waitCalls(t, herdr, "pane.send_input", 1)
	if got := strings.Join(herdr.trace("pane.send_input"), "\n"); !strings.Contains(got, "claude --session-id") {
		t.Fatalf("pane command did not start plain claude: %s", got)
	}
}

// The family is resolved once before the launcher list loads. A scan during the start can
// reclassify a custom launcher as agy; selecting the owner again at the end would then yield a
// nil owner and panic. The start keeps the early Claude decision and runs the Claude command.
func TestClaudeOwnerStableAcrossMidStartLauncherRefresh(t *testing.T) {
	useSignedInClaudeProbe(t)
	saveAndRestoreNodeLauncherState(t)
	// A custom alias named "claude" that only the discovery parser classifies as agy.
	parts := []string{"", "", "", "", "", "", "", "/opt/agent/bin/agy", "", ""}
	parts[1] = "claude\x1f/opt/agent/bin/agy\x1f\x1e"
	frame := launcherBegin + strings.Join(parts, "\x1d") + launcherEnd
	listed, _, _, _ := mergeLaunchers(frame)
	if !slices.ContainsFunc(listed, func(l proto.Launcher) bool { return l.Name == "claude" && l.Agent == agyAgent }) {
		t.Fatalf("discovery frame must list claude as agy: %+v", listed)
	}
	oldScan := scanLaunchersFunc
	scanLaunchersFunc = func(context.Context) ([]byte, error) { return []byte(frame), nil }
	t.Cleanup(func() { scanLaunchersFunc = oldScan })

	n, herdr, cwd := herdrNode(t)
	startHerdr(herdr, "w1:p2", proto.StatusUnknown)
	// Keep the ready window short: this test only needs the command typed before readiness.
	n.claudeStart = 50 * time.Millisecond
	n.claudeReady = 50 * time.Millisecond
	n.readyPoll = 10 * time.Millisecond
	// Entry resolution sees an empty discovery and defaults the unknown name to Claude.
	launcherCache.Lock()
	launcherCache.list = nil
	launcherCache.at = time.Time{}
	launcherCache.Unlock()

	// Synchronous startOnce: kind is resolved before the mid-start launcher scan reclassifies
	// the name as agy. The selected Claude owner must survive that refresh instead of going nil.
	// The fake pane has no ready Claude screen, so the start returns a readiness error after
	// typing; that is expected here. The regression is a nil owner panic before the command.
	_, _ = n.startOnce(context.Background(), cwd, "claude", "", "", "", proto.ModePlan, "", "", "", "")
	if got := strings.Join(herdr.trace("pane.send_input"), "\n"); !strings.Contains(got, "claude --session-id") {
		t.Fatalf("the start did not keep the early Claude owner: %s", got)
	}
}
