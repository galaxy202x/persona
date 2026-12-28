package panes

import (
	"iter"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/host"
)

// Agent is the live agent of session id, the zero value when absent.
func (b *PaneBook) Agent(id string) host.Agent { return b.agents[id] }

// AgentOK reports whether session id has a live row.
func (b *PaneBook) AgentOK(id string) (host.Agent, bool) {
	a, ok := b.agents[id]
	return a, ok
}

// Agents goes through the committed live rows, session id and agent.
func (b *PaneBook) Agents() iter.Seq2[string, host.Agent] { return maps.All(b.agents) }

// AgentCount is the number of committed live rows.
func (b *PaneBook) AgentCount() int { return len(b.agents) }

// AgentsSnapshot is a fresh copy of the live rows for use outside the node lock. The map is never nil, matching the
// empty table a node starts with before its first scan.
func (b *PaneBook) AgentsSnapshot() map[string]host.Agent {
	if b.agents == nil {
		return map[string]host.Agent{}
	}
	return maps.Clone(b.agents)
}

// OnAgentsList reports whether session id is a parked row shown on Claude's agents list.
func (b *PaneBook) OnAgentsList(id string) bool { return b.onList[id] }

// OnAgentsListSnapshot copies the list markers for a list build that reads them after releasing the lock.
func (b *PaneBook) OnAgentsListSnapshot() map[string]bool { return maps.Clone(b.onList) }

// LastPane is the last pane session id was seen live in, "" when none.
func (b *PaneBook) LastPane(id string) string { return b.lastPanes[id] }

// LastPanesKnown reports whether any scan has committed a last-pane table since the last engine reset.
func (b *PaneBook) LastPanesKnown() bool { return b.lastPanes != nil }

// Alias resolves a fallback row id to the session its pane turned out to run.
func (b *PaneBook) Alias(id string) (session string, ok bool) {
	a, ok := b.aliases[id]
	return a.id, ok
}

// Aliases goes through the fallback-row aliases.
func (b *PaneBook) Aliases() iter.Seq2[string, Alias] { return maps.All(b.aliases) }

// Alias is a fallback row id and the pane it was the row of.
type Alias struct {
	id   string
	pane string
}

// NewAlias builds a fallback alias for session id on pane.
func NewAlias(id, pane string) Alias { return Alias{id: id, pane: pane} }

// ID is the session the fallback row resolved to.
func (a Alias) ID() string { return a.id }

// Pane is the pane the fallback row was seen on.
func (a Alias) Pane() string { return a.pane }

// CommitRelabel is a binding rename decided by the scan: it changes the binding without ending its grant; the scan
// sweeps grants before releasing the lock. The caller read the pane's previous binding under the same lock for its
// own adjudication and deferred record writes.
type CommitRelabel struct {
	pane  string
	newID string
}

// NewCommitRelabel builds a binding rename in one scan commit.
func NewCommitRelabel(pane, newID string) CommitRelabel {
	return CommitRelabel{pane: pane, newID: newID}
}

// CommitAlias registers one fallback-row alias.
type CommitAlias struct {
	old   string
	alias Alias
}

// NewCommitAlias builds one alias registration in a scan commit.
func NewCommitAlias(old string, alias Alias) CommitAlias {
	return CommitAlias{old: old, alias: alias}
}

// ScanPlan is the identity change the root adjudication computed for one scan commit. Its tables replace the
// committed ones whole; the rename, alias and manual-row decisions apply in the same critical section.
type ScanPlan struct {
	agents          map[string]host.Agent
	onList          map[string]bool
	relabels        []CommitRelabel
	aliases         []CommitAlias
	dropManualPanes []string
}

// NewScanPlan starts a commit that replaces the active rows and agents-list markers whole.
func NewScanPlan(agents map[string]host.Agent, onList map[string]bool) ScanPlan {
	return ScanPlan{agents: agents, onList: onList}
}

// WithRelabel adds a binding rename to the plan.
func (p ScanPlan) WithRelabel(pane, newID string) ScanPlan {
	p.relabels = append(p.relabels, NewCommitRelabel(pane, newID))
	return p
}

// WithAlias adds a fallback-row alias to the plan.
func (p ScanPlan) WithAlias(old string, alias Alias) ScanPlan {
	p.aliases = append(p.aliases, NewCommitAlias(old, alias))
	return p
}

// WithDropManual adds a manual pane whose thread the scan no longer finds running there.
func (p ScanPlan) WithDropManual(pane string) ScanPlan {
	p.dropManualPanes = append(p.dropManualPanes, pane)
	return p
}

// CommitScan applies the scan's identity changes and replaces the active rows in one critical section: binding
// renames, alias registration and cleanup, stale manual rows, the active rows, the agents-list markers and last panes.
func (b *PaneBook) CommitScan(grants PaneGrants, plan ScanPlan) {
	for _, r := range plan.relabels {
		b.set(r.pane, r.newID)
	}
	if b.aliases == nil {
		b.aliases = map[string]Alias{}
	}
	for _, a := range plan.aliases {
		b.aliases[a.old] = a.alias
	}
	for _, pane := range plan.dropManualPanes {
		b.DropManual(grants, pane)
	}
	live := map[string]bool{}
	for _, a := range plan.agents {
		if a.PaneID != "" {
			live[a.PaneID] = true
		}
	}
	for fallback, alias := range b.aliases {
		if !live[alias.pane] {
			delete(b.aliases, fallback) // its pane is gone: nothing left to point at
		}
	}
	b.agents = plan.agents
	b.onList = plan.onList
	if b.lastPanes == nil {
		b.lastPanes = map[string]string{}
	}
	for id, a := range plan.agents {
		b.lastPanes[id] = a.PaneID
	}
}

// ForgetRows removes the active rows, agents-list markers and aliases bound to pane. The binding and grant are ended
// separately by Evict, so the pane's session can be dropped without touching its replacement.
func (b *PaneBook) ForgetRows(pane string) {
	for id, a := range b.agents {
		if a.PaneID != pane {
			continue
		}
		delete(b.agents, id)
		if b.onList[id] {
			b.onList = maps.Clone(b.onList)
			delete(b.onList, id)
		}
	}
	for id, alias := range b.aliases {
		if alias.pane == pane {
			delete(b.aliases, id)
		}
	}
}

// RemoveKindAgents deletes the active rows and list markers whose pane kind is one of kinds. The list map is cloned
// before the first deletion so a list build still reading it sees the old table.
func (b *PaneBook) RemoveKindAgents(kinds []string) {
	if len(kinds) == 0 {
		return
	}
	cloned := false
	for id, a := range b.agents {
		if !slices.Contains(kinds, host.ParsePane(a.PaneID).Kind) {
			continue
		}
		delete(b.agents, id)
		if b.onList[id] {
			if !cloned {
				b.onList = maps.Clone(b.onList)
				cloned = true
			}
			delete(b.onList, id)
		}
	}
}

// ClearRows resets the active rows, list markers and last panes on a whole-engine switch.
func (b *PaneBook) ClearRows() {
	b.agents = map[string]host.Agent{}
	b.onList = nil
	b.lastPanes = nil
}

// RemoveAgentIfPane deletes session's row only while it is bound to pane, and reports whether it did. It touches only
// the active row, as the failed-start cleanup did; the agents-list table is left for the scan that replaces it.
func (b *PaneBook) RemoveAgentIfPane(session, pane string) bool {
	a, ok := b.agents[session]
	if !ok || a.PaneID != pane {
		return false
	}
	delete(b.agents, session)
	return true
}

// MoveWaitingRowToThread moves the active row of a promoted waiting id to its thread and carries its agents-list marker
// with it. It returns whether a row moved.
func (b *PaneBook) MoveWaitingRowToThread(waitID, thread, pane string) bool {
	row, ok := b.agents[waitID]
	if !ok || row.PaneID != pane {
		return false
	}
	delete(b.agents, waitID)
	if _, exists := b.agents[thread]; !exists {
		b.agents[thread] = row
	}
	if b.onList[waitID] {
		b.onList = maps.Clone(b.onList)
		delete(b.onList, waitID)
		b.onList[thread] = true
	}
	return true
}

// PaneBookWithRows builds a book whose active rows and list markers are seeded directly. It is the single test
// seeding entry for white-box node tests; production writes go through CommitScan and the named operations.
func PaneBookWithRows(agents map[string]host.Agent, onList map[string]bool) PaneBook {
	return PaneBook{agents: agents, onList: onList}
}

// SetLastPanesForTest replaces the last-pane table directly for white-box tests.
func (b *PaneBook) SetLastPanesForTest(panes map[string]string) { b.lastPanes = panes }

// RegisterAliasForTest sets a fallback alias directly for white-box tests, without scan cleanup.
func (b *PaneBook) RegisterAliasForTest(old, id, pane string) {
	if b.aliases == nil {
		b.aliases = map[string]Alias{}
	}
	b.aliases[old] = NewAlias(id, pane)
}
