package panes

import (
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/host"
)

// WithoutPane drops pane from a host's agent or layout rows without mutating the backing array.
func WithoutPane(agents []host.Agent, pane string) []host.Agent {
	return slices.DeleteFunc(slices.Clone(agents), func(a host.Agent) bool { return a.PaneID == pane })
}

// ForgetAgents removes the agents, host rows and agents-list markers bound to pane for host kind. OnAgentsList is a
// pointer because a snapshot being serialized still reads the old map: the map is cloned before a marker is deleted.
func ForgetAgents(agents map[string]host.Agent, onAgentsList *map[string]bool, hostAgents map[string][]host.Agent, pane, kind string) {
	if rows, ok := hostAgents[kind]; ok {
		hostAgents[kind] = WithoutPane(rows, pane)
	}
	for id, a := range agents {
		if a.PaneID != pane {
			continue
		}
		delete(agents, id)
		if onAgentsList != nil && (*onAgentsList)[id] {
			*onAgentsList = maps.Clone(*onAgentsList)
			delete(*onAgentsList, id)
		}
	}
}

// ForgetAliases removes fallback rows whose pane matches. paneOf keeps the alias record's fields with its owner.
func ForgetAliases[V any](aliases map[string]V, pane string, paneOf func(V) string) {
	for id, alias := range aliases {
		if paneOf(alias) == pane {
			delete(aliases, id)
		}
	}
}

// CommitFence records the new host snapshot sequence and commits the node's agent generation after a pane eviction.
// The node holds its lock across this call.
func CommitFence(hostAgentsSeq *map[string]uint64, agentsGen, agentsCommitted *uint64, nextSeq func(kind string) uint64, kind string) uint64 {
	if *hostAgentsSeq == nil {
		*hostAgentsSeq = map[string]uint64{}
	}
	seq := nextSeq(kind)
	(*hostAgentsSeq)[kind] = seq
	*agentsGen++
	*agentsCommitted = *agentsGen
	return seq
}
