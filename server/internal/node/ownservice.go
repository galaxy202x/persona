package node

import (
	"context"
	"runtime"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

// launchers.own_service (docs/integrations/launchers.md "Device scope and on-demand delivery"): whether an agent harness
// already has a usable model service of its own on this computer, so a Persona-managed provider that skips such
// computers is not used here. Read with what the node already checks, never a model request:
//
//   - Claude Code: a Claude launcher in the login shell's rc file or on its PATH (launchers.list), or plain claude
//     signed in or given a key or gateway by its environment (claude.auth_status, claudeauth.go).
//   - Codex: a Codex alias in the rc file, or `codex login status` succeeding (a ChatGPT or API key login).
//   - Others (Antigravity, Oh My Pi): not known.
//
// Kept ten minutes (a minute when it could not tell).

var ownServiceCache struct {
	sync.Mutex
	at map[string]time.Time
	st map[string]proto.OwnServiceState
}

var (
	ownServiceFresh = 10 * time.Minute
	ownServiceRetry = time.Minute
)

// ownService is what agent's harness has of its own here (cached).
func (n *Node) ownService(ctx context.Context, agent string) proto.OwnServiceState {
	key := n.home + "\x00" + agent
	ownServiceCache.Lock()
	if at, ok := ownServiceCache.at[key]; ok {
		st := ownServiceCache.st[key]
		fresh := ownServiceFresh
		if !st.Known {
			fresh = ownServiceRetry
		}
		if time.Since(at) < fresh {
			ownServiceCache.Unlock()
			return st
		}
	}
	ownServiceCache.Unlock()
	st := n.findOwnService(ctx, agent)
	ownServiceCache.Lock()
	if ownServiceCache.at == nil {
		ownServiceCache.at, ownServiceCache.st = map[string]time.Time{}, map[string]proto.OwnServiceState{}
	}
	ownServiceCache.at[key], ownServiceCache.st[key] = time.Now(), st
	ownServiceCache.Unlock()
	return st
}

func (n *Node) findOwnService(ctx context.Context, agent string) proto.OwnServiceState {
	st := proto.OwnServiceState{Agent: agent}
	if agent == "" {
		// Legacy empty agent means the plain Claude harness; the name heuristic
		// is not used here because this is an explicit family query, not a name.
		st.Agent, agent = "claude", "claude"
	}
	family, err := n.familyForDeclaration(agent, "")
	if err != nil {
		// An explicit family this build does not recognize keeps the historical
		// "not known" answer rather than guessing Claude.
		return st
	}
	if !agentexec.DescriptorFact(n.driverRegistry, string(family), func(d agentexec.DriverDescriptor) bool {
		return d.Uses.OwnService
	}) {
		return st // the descriptor declares no local own-service probe for this harness
	}
	if list, err := n.launchers(ctx); err == nil && ownLauncher(list, string(family)) {
		st.Known, st.Own, st.Via = true, true, "launcher"
		return st
	}
	if family == agentexec.FamilyClaude {
		auth, err := n.claudeAuthStatus(ctx, "claude")
		switch {
		case err != nil:
		case auth.State == proto.ClaudeLoggedIn:
			st.Known, st.Own, st.Via = true, true, "login"
			if auth.KeySource != "" {
				st.Via = "api_key"
			}
		case auth.State == proto.ClaudeNotLoggedIn:
			st.Known = true
		}
		return st
	}
	st, _ = codex.LoginStatusDetail(ctx, st, runtime.GOOS, runLoginShellScript)
	return st
}

// runLoginShellScript runs one fixed shell script through the node login shell
// via the existing one-shot command runner.
func runLoginShellScript(ctx context.Context, script string) error {
	return oneShot(loginShell(ctx, script)).Run()
}

// ownLauncher: the list has a launcher of agent's that the user defined (a function, an alias or a wrapper script),
// not the plain CLI and not a runtime's.
func ownLauncher(list []proto.Launcher, agent string) bool {
	for _, l := range list {
		if l.Source != "" && l.Source != "zshrc" && l.Source != "path" {
			continue
		}
		a := l.Agent
		if a == "" {
			a = "claude"
		}
		if a == agent && l.Name != agent {
			return true
		}
	}
	return false
}
