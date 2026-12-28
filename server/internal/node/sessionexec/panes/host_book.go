package panes

import (
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// Layout is one host's space and slot names plus the usable panes of its last snapshot. It is a value read under the
// node lock; its maps stay inside the book and leave only through the read methods.
type Layout struct {
	spaces    map[string]host.Space
	slots     map[string]host.Slot
	panes     []host.Agent
	paneIndex map[string]int
	at        time.Time
}

// NewLayout takes ownership of the snapshot's maps and rows.
func NewLayout(spaces map[string]host.Space, slots map[string]host.Slot, panes []host.Agent, paneIndex map[string]int, at time.Time) Layout {
	return Layout{spaces: spaces, slots: slots, panes: panes, paneIndex: paneIndex, at: at}
}

// At is when the snapshot was taken.
func (l Layout) At() time.Time { return l.at }

// Space is the named workspace, false when the snapshot has none.
func (l Layout) Space(id string) (host.Space, bool) {
	s, ok := l.spaces[id]
	return s, ok
}

// Slot is the named slot, false when the snapshot has none.
func (l Layout) Slot(id string) (host.Slot, bool) {
	t, ok := l.slots[id]
	return t, ok
}

// PaneIndex is the pane's place in its slot, false when the host does not say.
func (l Layout) PaneIndex(pane string) (int, bool) {
	i, ok := l.paneIndex[pane]
	return i, ok
}

// SpaceCount is how many workspaces the layout has.
func (l Layout) SpaceCount() int { return len(l.spaces) }

// PaneCount is how many usable panes the layout has.
func (l Layout) PaneCount() int { return len(l.panes) }

// Spaces goes through the workspaces, id and value.
func (l Layout) Spaces() iter.Seq2[string, host.Space] { return maps.All(l.spaces) }

// SpaceValues goes through the workspaces.
func (l Layout) SpaceValues() iter.Seq[host.Space] { return maps.Values(l.spaces) }

// SlotValues goes through the slots.
func (l Layout) SlotValues() iter.Seq[host.Slot] { return maps.Values(l.slots) }

// Panes goes through the usable panes.
func (l Layout) Panes() iter.Seq[host.Agent] { return slices.Values(l.panes) }

// HostBook owns the host observations, layouts and the generations that fence them: the per-host snapshot sequence,
// the engine epoch and the merge generations. It has no lock of its own: the caller holds the node's for the whole
// call. The zero value is empty.
type HostBook struct {
	agents       map[string][]host.Agent // host kind -> its agents in the last accepted answer
	agyRaw       map[string]map[string]string
	layouts      map[string]Layout
	snapSeq      map[string]uint64 // host kind -> sequence handed out by the last refresh start
	agentsSeq    map[string]uint64 // host kind -> sequence of the answer last written into agents
	layoutSeq    map[string]uint64 // host kind -> sequence of the layout last written
	epoch        uint64            // engine switches; a refresh applies only when no switch happened meanwhile
	mergeGen     uint64            // numbers each merge of agents as it is taken
	committedGen uint64            // newest merge written into the active rows
}

// Epoch is the current engine generation.
func (b *HostBook) Epoch() uint64 { return b.epoch }

// BeginRefresh takes the engine epoch and a fresh snapshot sequence for every target kind, in target order. A refresh
// that outlives an engine switch or a newer sequence must not write its answer.
func (b *HostBook) BeginRefresh(kinds []string) (epoch uint64, seqs []uint64) {
	epoch = b.epoch
	seqs = make([]uint64, len(kinds))
	for i, kind := range kinds {
		seqs[i] = b.nextSnapSeq(kind)
	}
	return epoch, seqs
}

// BeginOne is BeginRefresh for one host.
func (b *HostBook) BeginOne(kind string) (epoch, seq uint64) {
	epoch, seqs := b.BeginRefresh([]string{kind})
	return epoch, seqs[0]
}

// SnapSeq is the sequence last handed out for kind.
func (b *HostBook) SnapSeq(kind string) uint64 { return b.snapSeq[kind] }

// AcceptAnswer writes one host's answer when its sequence is not older than the answer already kept. It returns
// whether it wrote. A newer snapshot of the host stays (#2133).
func (b *HostBook) AcceptAnswer(kind string, seq uint64, agents []host.Agent, agyRaw map[string]string) bool {
	if seq < b.agentsSeq[kind] {
		return false
	}
	if b.agentsSeq == nil {
		b.agentsSeq = map[string]uint64{}
	}
	if b.agents == nil {
		b.agents = map[string][]host.Agent{}
	}
	if b.agyRaw == nil {
		b.agyRaw = map[string]map[string]string{}
	}
	b.agentsSeq[kind] = seq
	b.agents[kind] = agents
	b.agyRaw[kind] = agyRaw
	return true
}

// AcceptLayout writes one host's layout when its sequence is not older. Sequence 0 writes without moving the sequence,
// as a snapshot taken outside a numbered refresh does.
func (b *HostBook) AcceptLayout(kind string, seq uint64, l Layout) {
	if b.layoutSeq == nil {
		b.layoutSeq = map[string]uint64{}
	}
	if seq == 0 || seq >= b.layoutSeq[kind] {
		if seq > 0 {
			b.layoutSeq[kind] = seq
		}
		if b.layouts == nil {
			b.layouts = map[string]Layout{}
		}
		b.layouts[kind] = l
	}
}

// BeginMerge takes the next merge generation and the union of every host's kept rows. The caller builds the union
// under the lock and adjudicates outside it.
func (b *HostBook) BeginMerge() (gen uint64, union []host.Agent) {
	b.mergeGen++
	gen = b.mergeGen
	union = slices.Concat(slices.Collect(maps.Values(b.agents))...)
	return gen, union
}

// CommitMerge accepts gen only when it is not behind the committed merge. A merge still running does not fence a newer
// one: only a merge already written does (#17826). gen 0 is the legacy setAgents path, which takes no fence.
func (b *HostBook) CommitMerge(gen uint64) bool {
	if gen != 0 {
		if gen < b.committedGen {
			return false
		}
		b.committedGen = gen
	}
	return true
}

// MergeGen is the generation last taken.
func (b *HostBook) MergeGen() uint64 { return b.mergeGen }

// CommittedGen is the generation last committed.
func (b *HostBook) CommittedGen() uint64 { return b.committedGen }

// Agents goes through one host's kept rows.
func (b *HostBook) Agents(kind string) iter.Seq[host.Agent] { return slices.Values(b.agents[kind]) }

// AllAgents goes through every host's kept rows, kind and rows.
func (b *HostBook) AllAgents() iter.Seq2[string, []host.Agent] { return maps.All(b.agents) }

// AgentsClone is a copy of one host's rows for use after the lock is released.
func (b *HostBook) AgentsClone(kind string) []host.Agent { return slices.Clone(b.agents[kind]) }

// AgentsMapClone is a shallow copy of the host map for a boundary that still takes the map; the row slices are shared
// and only read.
func (b *HostBook) AgentsMapClone() map[string][]host.Agent { return maps.Clone(b.agents) }

// HostAnswered reports whether kind has a kept answer.
func (b *HostBook) HostAnswered(kind string) bool { _, ok := b.agents[kind]; return ok }

// AgyRawForPane goes through the raw agy conversation each host reported for pane.
func (b *HostBook) AgyRawForPane(pane string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, byPane := range b.agyRaw {
			if !yield(byPane[pane]) {
				return
			}
		}
	}
}

// LayoutOf is the layout of one host, false when it has none.
func (b *HostBook) LayoutOf(kind string) (Layout, bool) {
	l, ok := b.layouts[kind]
	return l, ok
}

// Layouts goes through every kept layout, kind and layout.
func (b *HostBook) Layouts() iter.Seq2[string, Layout] { return maps.All(b.layouts) }

// AllLayoutPanes goes through every usable pane of every layout.
func (b *HostBook) AllLayoutPanes() iter.Seq[host.Agent] {
	return func(yield func(host.Agent) bool) {
		for _, l := range b.layouts {
			for _, p := range l.panes {
				if !yield(p) {
					return
				}
			}
		}
	}
}

// HasLayout reports whether any host has a layout.
func (b *HostBook) HasLayout() bool { return len(b.layouts) > 0 }

// ForgetPane removes pane from one host's agent rows and advances the snapshot and merge fences so an old scan cannot
// write it back. It returns the new sequence. The pane's layout and raw observation stay: a non-herdr shell-only exit
// keeps the terminal pane in the layout.
func (b *HostBook) ForgetPane(pane, kind string) uint64 {
	if rows, ok := b.agents[kind]; ok {
		b.agents[kind] = withoutPane(rows, pane)
	}
	seq := b.nextSnapSeq(kind)
	if b.agentsSeq == nil {
		b.agentsSeq = map[string]uint64{}
	}
	b.agentsSeq[kind] = seq
	b.mergeGen++
	b.committedGen = b.mergeGen
	return seq
}

// EvictPane removes pane from the host rows, the raw agy observation and the layout, and advances every fence. The
// pane itself is gone, so all of its observation goes.
func (b *HostBook) EvictPane(pane, kind string) uint64 {
	seq := b.ForgetPane(pane, kind)
	if byPane, ok := b.agyRaw[kind]; ok {
		delete(byPane, pane)
	}
	if l, ok := b.layouts[kind]; ok {
		l.panes = withoutPane(l.panes, pane)
		l.paneIndex = maps.Clone(l.paneIndex)
		delete(l.paneIndex, pane)
		b.layouts[kind] = l
	}
	if b.layoutSeq == nil {
		b.layoutSeq = map[string]uint64{}
	}
	b.layoutSeq[kind] = seq
	return seq
}

// SwitchAllHosts is the whole-engine switch invalidation: every observation and layout goes, the snapshot sequences
// stay (a refresh already handed out keeps its number), and the engine and merge generations advance.
func (b *HostBook) SwitchAllHosts() {
	b.epoch++
	b.mergeGen++
	b.agents = nil
	b.agyRaw = nil
	b.layouts = nil
	b.agentsSeq = nil
	b.layoutSeq = nil
}

// RemoveHosts is the module-switch invalidation for the removed kinds: their rows, raw observations, layouts and the
// two answer/layout sequences go. The snapshot sequence and merge generation stay; only the engine generation advances.
func (b *HostBook) RemoveHosts(kinds []string) {
	b.epoch++
	for _, kind := range kinds {
		delete(b.agents, kind)
		delete(b.agyRaw, kind)
		delete(b.layouts, kind)
		delete(b.layoutSeq, kind)
		delete(b.agentsSeq, kind)
	}
}

// RemoveBotmux is the botmux-off invalidation: only its host rows go. Its raw observation and layout are not touched.
func (b *HostBook) RemoveBotmux() {
	b.epoch++
	delete(b.agents, host.Botmux)
}

func (b *HostBook) nextSnapSeq(kind string) uint64 {
	if b.snapSeq == nil {
		b.snapSeq = map[string]uint64{}
	}
	b.snapSeq[kind]++
	return b.snapSeq[kind]
}

// withoutPane drops pane from a host's agent or layout rows without mutating the backing array.
func withoutPane(agents []host.Agent, pane string) []host.Agent {
	return slices.DeleteFunc(slices.Clone(agents), func(a host.Agent) bool { return a.PaneID == pane })
}
