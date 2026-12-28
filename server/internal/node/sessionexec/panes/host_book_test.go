package panes

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"pgregory.net/rapid"
)

var testKinds = []string{host.Herdr, host.Orca, host.Tern, host.Rex, host.Botmux}

func agentFor(kind, pane string) host.Agent {
	return host.Agent{Agent: "codex", PaneID: kind + ":" + pane}
}

func layoutWith(panes ...string) Layout {
	rows := make([]host.Agent, 0, len(panes))
	index := map[string]int{}
	for i, p := range panes {
		rows = append(rows, host.Agent{PaneID: p})
		index[p] = i
	}
	return NewLayout(nil, nil, rows, index, time.Time{})
}

func TestAcceptAnswerOldSequenceDoesNotOverwrite(t *testing.T) {
	var b HostBook
	_, seqs := b.BeginRefresh([]string{host.Herdr})
	seq := seqs[0]
	if !b.AcceptAnswer(host.Herdr, seq, []host.Agent{agentFor(host.Herdr, "p1")}, map[string]string{"p1": "c1"}) {
		t.Fatal("first answer should be written")
	}
	if b.AcceptAnswer(host.Herdr, seq-1, []host.Agent{agentFor(host.Herdr, "old")}, nil) {
		t.Fatal("older sequence must not overwrite")
	}
	if got := len(b.agents[host.Herdr]); got != 1 {
		t.Fatalf("rows = %d, want 1", got)
	}
	if !b.AcceptAnswer(host.Herdr, seq+1, []host.Agent{agentFor(host.Herdr, "p2")}, nil) {
		t.Fatal("newer answer should be written")
	}
	if got := len(b.agents[host.Herdr]); got != 1 {
		t.Fatalf("newer answer replaced rows with %d", got)
	}
}

func TestAcceptLayoutZeroSequenceWritesWithoutAdvancing(t *testing.T) {
	var b HostBook
	b.AcceptLayout(host.Herdr, 0, layoutWith("p1"))
	if b.layoutSeq[host.Herdr] != 0 {
		t.Fatalf("seq 0 advanced layout sequence to %d", b.layoutSeq[host.Herdr])
	}
	b.AcceptLayout(host.Herdr, 0, layoutWith("p2"))
	if len(b.layouts[host.Herdr].panes) != 1 {
		t.Fatal("second seq-0 layout did not replace the first")
	}
	_, seqs := b.BeginRefresh([]string{host.Herdr})
	b.AcceptLayout(host.Herdr, seqs[0], layoutWith("p3"))
	if b.layoutSeq[host.Herdr] != seqs[0] {
		t.Fatalf("layout seq = %d, want %d", b.layoutSeq[host.Herdr], seqs[0])
	}
	if len(b.layouts[host.Herdr].panes) != 1 {
		t.Fatal("numbered layout did not replace the previous one")
	}
}

// A merge already taken but still running does not fence an older one: only a committed merge does (#17826).
func TestCommitMergeOnlyRejectsBehindCommitted(t *testing.T) {
	var b HostBook
	gen1, _ := b.BeginMerge()
	gen2, _ := b.BeginMerge()
	if gen1 != 1 || gen2 != 2 {
		t.Fatalf("generations = %d, %d", gen1, gen2)
	}
	if !b.CommitMerge(gen1) {
		t.Fatal("merge 1 must commit while merge 2 is still running")
	}
	if !b.CommitMerge(gen2) {
		t.Fatal("merge 2 must commit after merge 1")
	}
	if b.CommitMerge(gen1) {
		t.Fatal("merge 1 behind the committed merge 2 must be rejected")
	}
	if b.CommitMerge(0) == false {
		t.Fatal("gen 0 (no fence) is accepted")
	}
}

func TestEvictPaneFencesOldScanAndClearsObservation(t *testing.T) {
	var b HostBook
	b.AcceptAnswer(host.Herdr, 1, []host.Agent{agentFor(host.Herdr, "p1"), agentFor(host.Herdr, "p2")},
		map[string]string{"herdr:p1": "c1", "herdr:p2": "c2"})
	b.AcceptLayout(host.Herdr, 1, layoutWith("herdr:p1", "herdr:p2"))
	b.BeginMerge()
	seq := b.EvictPane("herdr:p1", host.Herdr)
	if seq != b.SnapSeq(host.Herdr) {
		t.Fatalf("returned seq %d != snap %d", seq, b.SnapSeq(host.Herdr))
	}
	if b.CommittedGen() != b.MergeGen() || b.CommittedGen() == 0 {
		t.Fatalf("committed %d should advance to merge %d", b.CommittedGen(), b.MergeGen())
	}
	rows := b.agents[host.Herdr]
	if len(rows) != 1 || rows[0].PaneID != "herdr:p2" {
		t.Fatalf("host rows not trimmed to the surviving pane: %+v", rows)
	}
	raw := b.agyRaw[host.Herdr]
	if _, ok := raw["herdr:p1"]; ok {
		t.Fatal("evicted pane raw observation remains")
	}
	if raw["herdr:p2"] != "c2" {
		t.Fatalf("other pane raw observation was removed: %v", raw)
	}
	if len(b.layouts[host.Herdr].panes) != 1 || b.layouts[host.Herdr].panes[0].PaneID != "herdr:p2" {
		t.Fatal("layout was not trimmed to the surviving pane")
	}
	if b.layoutSeq[host.Herdr] != seq || b.agentsSeq[host.Herdr] != seq {
		t.Fatalf("answer/layout seq = %d/%d, want %d", b.agentsSeq[host.Herdr], b.layoutSeq[host.Herdr], seq)
	}
	if b.CommitMerge(1) {
		t.Fatal("old merge must be rejected after eviction advanced the committed generation")
	}
}

// A non-herdr shell-only exit removes the agent row and fences the scan but keeps the terminal layout.
func TestForgetPaneKeepsLayout(t *testing.T) {
	var b HostBook
	b.AcceptAnswer(host.Orca, 1, []host.Agent{agentFor(host.Orca, "p1")}, nil)
	b.AcceptLayout(host.Orca, 1, layoutWith("orca:p1"))
	seq := b.ForgetPane("orca:p1", host.Orca)
	if len(b.agents[host.Orca]) != 0 {
		t.Fatal("agent row removed")
	}
	if len(b.layouts[host.Orca].panes) != 1 {
		t.Fatal("layout pane must stay for a shell-only exit")
	}
	if b.layoutSeq[host.Orca] != 1 {
		t.Fatalf("layout sequence changed to %d", b.layoutSeq[host.Orca])
	}
	if b.agentsSeq[host.Orca] != seq {
		t.Fatalf("answer seq = %d want %d", b.agentsSeq[host.Orca], seq)
	}
}

func TestSwitchAllHostsKeepsSnapshotSeq(t *testing.T) {
	var b HostBook
	_, _ = b.BeginRefresh([]string{host.Herdr, host.Orca})
	b.AcceptAnswer(host.Herdr, 1, []host.Agent{agentFor(host.Herdr, "p1")}, map[string]string{"p1": "c"})
	b.AcceptLayout(host.Herdr, 1, layoutWith("p1"))
	epoch, mergeGen := b.Epoch(), b.MergeGen()
	committed := b.CommittedGen()
	snap := b.SnapSeq(host.Herdr)
	b.SwitchAllHosts()
	if b.Epoch() != epoch+1 {
		t.Fatal("engine epoch must advance")
	}
	if b.MergeGen() != mergeGen+1 {
		t.Fatal("merge generation must advance")
	}
	if b.CommittedGen() != committed {
		t.Fatal("committed generation is not advanced by a switch")
	}
	if b.SnapSeq(host.Herdr) != snap {
		t.Fatal("snapshot sequence must be kept")
	}
	if b.HostAnswered(host.Herdr) || (b.agyRaw[host.Herdr] != nil) || len(b.layouts) != 0 ||
		b.agentsSeq[host.Herdr] != 0 || b.layoutSeq[host.Herdr] != 0 {
		t.Fatal("observations and answer/layout sequences must be cleared")
	}
}

func TestRemoveHostsScopedToKinds(t *testing.T) {
	var b HostBook
	_, _ = b.BeginRefresh([]string{host.Herdr, host.Orca, host.Tern})
	for _, kind := range []string{host.Herdr, host.Orca, host.Tern} {
		b.AcceptAnswer(kind, 1, []host.Agent{agentFor(kind, "p1")}, map[string]string{"p1": "c"})
		b.AcceptLayout(kind, 1, layoutWith("p1"))
	}
	epoch, mergeGen := b.Epoch(), b.MergeGen()
	snapHerdr := b.SnapSeq(host.Herdr)
	b.RemoveHosts([]string{host.Tern})
	if b.Epoch() != epoch+1 {
		t.Fatal("engine epoch must advance")
	}
	if b.MergeGen() != mergeGen {
		t.Fatal("merge generation must not advance on host removal")
	}
	if b.SnapSeq(host.Tern) != 1 || b.SnapSeq(host.Herdr) != snapHerdr {
		t.Fatal("snapshot sequences must stay")
	}
	if b.HostAnswered(host.Tern) || (b.agyRaw[host.Tern] != nil) {
		t.Fatal("removed host observations must go")
	}
	if _, ok := b.LayoutOf(host.Tern); ok {
		t.Fatal("removed host layout must go")
	}
	if b.agentsSeq[host.Tern] != 0 || b.layoutSeq[host.Tern] != 0 {
		t.Fatal("removed host answer/layout sequences must go")
	}
	if !b.HostAnswered(host.Herdr) || !b.HostAnswered(host.Orca) || len(b.layouts) != 2 {
		t.Fatal("other hosts must be untouched")
	}
}

func TestRemoveBotmuxOnlyDeletesHostRows(t *testing.T) {
	var b HostBook
	_, _ = b.BeginRefresh([]string{host.Botmux, host.Herdr})
	b.AcceptAnswer(host.Botmux, 1, []host.Agent{agentFor(host.Botmux, "p1")}, map[string]string{"p1": "c"})
	b.AcceptLayout(host.Botmux, 1, layoutWith("botmux:p1"))
	b.AcceptAnswer(host.Herdr, 1, []host.Agent{agentFor(host.Herdr, "p9")}, nil)
	epoch := b.Epoch()
	b.RemoveBotmux()
	if b.Epoch() != epoch+1 {
		t.Fatal("engine epoch must advance")
	}
	if b.HostAnswered(host.Botmux) {
		t.Fatal("botmux host rows must be deleted")
	}
	if !(b.agyRaw[host.Botmux] != nil) || len(b.layouts[host.Botmux].panes) != 1 {
		t.Fatal("botmux raw observation and layout must stay")
	}
	if !b.HostAnswered(host.Herdr) {
		t.Fatal("other hosts must be untouched")
	}
}

// hostModel is the simple rule set the book must match.
type hostModel struct {
	epoch, mergeGen, committed uint64
	snapSeq                    map[string]uint64
	agentsSeq                  map[string]uint64
	layoutSeq                  map[string]uint64
	agents                     map[string]map[string]bool
	raw                        map[string]map[string]string
	layouts                    map[string]map[string]bool
}

func newHostModel() *hostModel {
	return &hostModel{
		snapSeq:   map[string]uint64{},
		agentsSeq: map[string]uint64{},
		layoutSeq: map[string]uint64{},
		agents:    map[string]map[string]bool{},
		raw:       map[string]map[string]string{},
		layouts:   map[string]map[string]bool{},
	}
}

func (m *hostModel) refresh(kinds []string) uint64 {
	for _, k := range kinds {
		m.snapSeq[k]++
	}
	return m.epoch
}

func (m *hostModel) answer(kind string, seq uint64, panes []string, raw map[string]string) {
	if seq < m.agentsSeq[kind] {
		return
	}
	m.agentsSeq[kind] = seq
	if m.agents == nil {
		m.agents = map[string]map[string]bool{}
	}
	rows := map[string]bool{}
	for _, p := range panes {
		rows[p] = true
	}
	m.agents[kind] = rows
	if raw != nil {
		if m.raw == nil {
			m.raw = map[string]map[string]string{}
		}
		m.raw[kind] = maps.Clone(raw)
	}
}

func (m *hostModel) layout(kind string, seq uint64, panes []string) {
	if seq != 0 && seq < m.layoutSeq[kind] {
		return
	}
	if seq > 0 {
		m.layoutSeq[kind] = seq
	}
	if m.layouts == nil {
		m.layouts = map[string]map[string]bool{}
	}
	rows := map[string]bool{}
	for _, p := range panes {
		rows[p] = true
	}
	m.layouts[kind] = rows
}

func (m *hostModel) beginMerge() uint64 {
	m.mergeGen++
	return m.mergeGen
}

func (m *hostModel) commit(gen uint64) bool {
	if gen == 0 {
		return true
	}
	if gen < m.committed {
		return false
	}
	m.committed = gen
	return true
}

func (m *hostModel) forgetPane(pane, kind string) {
	delete(m.agents[kind], pane)
	m.snapSeq[kind]++
	m.agentsSeq[kind] = m.snapSeq[kind]
	m.mergeGen++
	m.committed = m.mergeGen
}

func (m *hostModel) evictPane(pane, kind string) {
	m.forgetPane(pane, kind)
	delete(m.raw[kind], pane)
	delete(m.layouts[kind], pane)
	m.layoutSeq[kind] = m.snapSeq[kind]
}

func (m *hostModel) switchAll() {
	m.epoch++
	m.mergeGen++
	clear(m.agents)
	clear(m.raw)
	clear(m.layouts)
	clear(m.agentsSeq)
	clear(m.layoutSeq)
}

func (m *hostModel) removeHosts(kinds []string) {
	m.epoch++
	for _, k := range kinds {
		delete(m.agents, k)
		delete(m.raw, k)
		delete(m.layouts, k)
		delete(m.layoutSeq, k)
		delete(m.agentsSeq, k)
	}
}

func (m *hostModel) removeBotmux() {
	m.epoch++
	delete(m.agents, host.Botmux)
}

func samePaneSet(got, want map[string]bool) bool {
	if len(got) != len(want) {
		return false
	}
	for p := range want {
		if !got[p] {
			return false
		}
	}
	return true
}

func (m *hostModel) check(t *testing.T, b *HostBook) {
	t.Helper()
	if b.Epoch() != m.epoch || b.MergeGen() != m.mergeGen || b.CommittedGen() != m.committed {
		t.Fatalf("generations: book (%d,%d,%d) model (%d,%d,%d)",
			b.Epoch(), b.MergeGen(), b.CommittedGen(), m.epoch, m.mergeGen, m.committed)
	}
	for _, k := range testKinds {
		if b.SnapSeq(k) != m.snapSeq[k] || b.agentsSeq[k] != m.agentsSeq[k] || b.layoutSeq[k] != m.layoutSeq[k] {
			t.Fatalf("seq %s: book (%d,%d,%d) model (%d,%d,%d)", k,
				b.SnapSeq(k), b.agentsSeq[k], b.layoutSeq[k], m.snapSeq[k], m.agentsSeq[k], m.layoutSeq[k])
		}
		gotAgents := map[string]bool{}
		for a := range b.Agents(k) {
			gotAgents[a.PaneID] = true
		}
		if !samePaneSet(gotAgents, m.agents[k]) {
			t.Fatalf("agents %s: %v want %v", k, gotAgents, m.agents[k])
		}
		gotLayout := map[string]bool{}
		if l, ok := b.LayoutOf(k); ok {
			for p := range l.Panes() {
				gotLayout[p.PaneID] = true
			}
		}
		if !samePaneSet(gotLayout, m.layouts[k]) {
			t.Fatalf("layout %s: %v want %v", k, gotLayout, m.layouts[k])
		}
		_, rawWant := m.raw[k]
		if (b.agyRaw[k] != nil) != rawWant {
			t.Fatalf("raw presence %s: book=%v model=%v", k, (b.agyRaw[k] != nil), rawWant)
		}
	}
	if len(b.layouts) != len(m.layouts) {
		t.Fatalf("layout count %d want %d", len(b.layouts), len(m.layouts))
	}
}

// TestHostBookRapid interleaves refresh, answer, layout, merge commit, eviction and the three invalidations and checks
// the book against the rule model after every step.
func TestHostBookRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var b HostBook
		m := newHostModel()
		steps := rapid.IntRange(1, 80).Draw(rt, "steps")
		for range steps {
			switch rapid.IntRange(0, 9).Draw(rt, "op") {
			case 0:
				kinds := rapid.SliceOf(rapid.SampledFrom(testKinds)).Draw(rt, "kinds")
				kinds = slices.Clone(kinds[:min(len(kinds), 3)])
				if len(kinds) == 0 {
					kinds = []string{testKinds[0]}
				}
				slices.Sort(kinds)
				kinds = slices.Compact(kinds)
				epoch, seqs := b.BeginRefresh(kinds)
				if epoch != m.refresh(kinds) {
					t.Fatal("refresh epoch mismatch")
				}
				for i, k := range kinds {
					if seqs[i] != m.snapSeq[k] {
						t.Fatalf("refresh seq for %s", k)
					}
				}
			case 1:
				k := rapid.SampledFrom(testKinds).Draw(rt, "kind")
				seq := rapid.Uint64Range(0, m.snapSeq[k]+2).Draw(rt, "seq")
				panes := rapid.SliceOf(rapid.SampledFrom([]string{"p1", "p2", "p3"})).Draw(rt, "panes")
				raw := map[string]string{}
				var rows []host.Agent
				var full []string
				for _, p := range panes {
					fp := k + ":" + p
					full = append(full, fp)
					raw[fp] = "c-" + fp
					rows = append(rows, agentFor(k, p))
				}
				b.AcceptAnswer(k, seq, rows, raw)
				m.answer(k, seq, full, raw)
			case 2:
				k := rapid.SampledFrom(testKinds).Draw(rt, "kind")
				seq := rapid.Uint64Range(0, m.snapSeq[k]+2).Draw(rt, "seq")
				panes := rapid.SliceOf(rapid.SampledFrom([]string{"p1", "p2", "p3"})).Draw(rt, "panes")
				full := make([]string, 0, len(panes))
				for _, p := range panes {
					full = append(full, k+":"+p)
				}
				b.AcceptLayout(k, seq, layoutWith(full...))
				m.layout(k, seq, full)
			case 3:
				gen, _ := b.BeginMerge()
				m.beginMerge()
				_ = gen
			case 4:
				gen := rapid.Uint64Range(0, m.mergeGen+1).Draw(rt, "gen")
				got := b.CommitMerge(gen)
				want := m.commit(gen)
				if got != want {
					t.Fatalf("commit gen %d: book=%v model=%v", gen, got, want)
				}
			case 5:
				k := rapid.SampledFrom(testKinds).Draw(rt, "kind")
				pane := k + ":" + rapid.SampledFrom([]string{"p1", "p2", "p3"}).Draw(rt, "pane")
				b.ForgetPane(pane, k)
				m.forgetPane(pane, k)
			case 6:
				k := rapid.SampledFrom(testKinds).Draw(rt, "kind")
				pane := k + ":" + rapid.SampledFrom([]string{"p1", "p2", "p3"}).Draw(rt, "pane")
				b.EvictPane(pane, k)
				m.evictPane(pane, k)
			case 7:
				b.SwitchAllHosts()
				m.switchAll()
			case 8:
				kinds := rapid.SliceOf(rapid.SampledFrom(testKinds)).Draw(rt, "kinds")
				kinds = slices.Clone(kinds[:min(len(kinds), 3)])
				if len(kinds) == 0 {
					kinds = []string{testKinds[0]}
				}
				slices.Sort(kinds)
				kinds = slices.Compact(kinds)
				b.RemoveHosts(kinds)
				m.removeHosts(kinds)
			case 9:
				b.RemoveBotmux()
				m.removeBotmux()
			}
			m.check(t, &b)
		}
	})
}

// TestHostBookEvictionInterleavesBindingAndPromote drives the book and PaneBook together the way the root eviction does:
// eviction ends the binding and grant, and a row waiting on the evicted pane cannot promote afterwards.
func TestHostBookEvictionInterleavesBindingAndPromote(t *testing.T) {
	var hostBook HostBook
	var panes PaneBook
	grants := &recordingGrants{}
	pane := "orca:p1"
	wait := NewWait("wait-1", pane, "/tmp", time.Now(), false, "")
	panes.AddManualWait(wait)
	hostBook.AcceptAnswer(host.Orca, 1, []host.Agent{agentFor(host.Orca, "p1")}, nil)
	hostBook.AcceptLayout(host.Orca, 1, layoutWith("orca:p1"))
	hostBook.BeginMerge()

	ended := panes.Evict(grants, pane)
	if ended != wait {
		t.Fatalf("Evict returned %v, want the waiting row", ended)
	}
	hostBook.EvictPane(pane, host.Orca)
	if panes.Session(pane) != "" {
		t.Fatal("evicted pane keeps a binding")
	}
	if !slices.Equal(grants.revoked, []string{pane}) {
		t.Fatalf("revoked grants = %v, want %q", grants.revoked, pane)
	}
	if panes.Promote(grants, wait, "thread-1", "", time.Now()) {
		t.Fatal("a wait row ended by eviction must not promote")
	}
	if len(hostBook.agents[host.Orca]) != 0 || len(hostBook.layouts[host.Orca].panes) != 0 {
		t.Fatal("host observation not evicted with the pane")
	}
}

type recordingGrants struct {
	bindings []string
	rebinds  []string
	revoked  []string
}

func (g *recordingGrants) Bind(token, pane, session string, waiting bool) bool {
	g.bindings = append(g.bindings, pane)
	return true
}
func (g *recordingGrants) RebindPane(pane, oldSession, newSession string) {
	g.rebinds = append(g.rebinds, pane)
}
func (g *recordingGrants) RevokePane(pane string) { g.revoked = append(g.revoked, pane) }
