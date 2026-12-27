package agentexec

import "github.com/nwverse/persona/server/internal/proto"

// LauncherView is a launcher as launchers.list answers: the launcher wire value
// plus the agent it starts, for hubs that read agent_type.
type LauncherView struct {
	proto.Launcher
	AgentType string `json:"agent_type,omitempty"`
}

// LauncherListReply is the launchers.list wire response returned by a node.
// Partial reports that login-shell discovery did not complete (for example
// because the shell scan failed or a cache-only read ran before any shell scan
// completed) and only independently usable overlays are included. Older nodes
// omit partial, which decodes as false.
type LauncherListReply struct {
	Launchers   []LauncherView `json:"launchers"`
	Shell       string         `json:"shell,omitempty"`
	RCFile      string         `json:"rc_file,omitempty"`
	Host        string         `json:"host,omitempty"`
	HostRuntime bool           `json:"host_runtime,omitempty"`
	Partial     bool           `json:"partial,omitempty"`
}

// ResolveLauncherListOutcome decides whether a launchers.list reply is partial
// and whether independently usable overlays suppress a login-shell error.
// Forced refresh reads retain shellErr so recovery callers never mistake an
// overlay-only catalog for fresh evidence that a shell launcher disappeared.
func ResolveLauncherListOutcome(shellErr error, shellListMissing, forced, hasOverlay bool) (partial bool, outErr error) {
	partial = shellErr != nil || shellListMissing
	outErr = shellErr
	if !forced && hasOverlay {
		outErr = nil
	}
	return partial, outErr
}

// TypedLaunchers dedupes launchers by name, fills the historical agent_type
// field, and projects each launcher's driver descriptor from registry. A nil
// registry preserves the static built-in projection.
func TypedLaunchers(list []proto.Launcher, registry *Registry) []LauncherView {
	out := make([]LauncherView, 0, len(list))
	seen := map[string]bool{}
	for _, l := range list {
		if seen[l.Name] {
			continue
		}
		agentType := l.Agent
		if agentType == "" {
			agentType = string(FamilyForName(l.Name))
		}
		l.Driver = registry.WireForLauncher(l)
		// Outside the legacy agy sign-in path, only a live descriptor+invoker
		// pair authorizes this bit. Recompute it rather than trusting any value
		// carried through an internal launcher projection. Disconnect/reconnect
		// revocation therefore takes effect on the next launchers.list read.
		if isRuntimeLauncherSource(l.Source) && l.Source != string(FamilyAgy) {
			_, _, _, dynamic := LookupDynamicModelInvoker(registry, l.Source, agentType)
			l.ModelRun = dynamic
		}
		out = append(out, LauncherView{Launcher: l, AgentType: agentType})
		seen[l.Name] = true
	}
	return out
}
