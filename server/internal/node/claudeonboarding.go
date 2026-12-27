package node

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
)

// A headless `claude -p` probe answers with first-run setup unfinished, but an interactive start stops on those
// screens; the health check reads hasCompletedOnboarding first and fails with the cause. The pure global-config
// resolution, readiness verdict and hint text live in node/agentexec/claude/coreflow_w9b.go.

// claudeOnboardingReady reports whether first-run setup is finished; known=false means the state cannot be judged and
// the caller runs the real probe instead of failing on a guess.
func (n *Node) claudeOnboardingReady(ctx context.Context) (ready, known bool) {
	path := claude.ResolveOnboardingConfig(ctx, os.Environ(), shellClaudeConfigDir)
	return claude.OnboardingReady(path, n.claudeConfigDirs())
}

// shellClaudeConfigDir reads CLAUDE_CONFIG_DIR from the interactive login shell when the default config file is absent.
func shellClaudeConfigDir(ctx context.Context) string {
	pctx, cancel := context.WithTimeout(ctx, claude.OnboardingShellEnvTimeout)
	defer cancel()
	out, err := oneShot(loginShell(pctx, localEnvironmentRead("CLAUDE_CONFIG_DIR", ""))).Output()
	if err != nil {
		return ""
	}
	return claude.LastShellLine(string(out))
}

// onboardingBlockHint turns the interactive start's generic readiness timeout into the unfinished-setup error.
func (n *Node) onboardingBlockHint(ctx context.Context) string {
	ready, known := n.claudeOnboardingReady(ctx)
	return claude.OnboardingBlockHint(ready, known)
}
