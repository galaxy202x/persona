package memoryapp

import (
	"crypto/sha256"
	"encoding/binary"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// StandingScopeKey returns a canonical scope key combining conversation role, caller scene,
// and visibility scope (space, domain, receiver domain, assembly mode, projects, authorized tiers,
// confirmed topics, task context, language, applicability check).
// Conversations with different visibility scopes never share a key. Unverified, outward,
// handoff, lockscreen, or third-party scenes return "" so callers remain strictly isolated per session.
func (s Scene) StandingScopeKey(role, lang string, spaceKnown, memoryCheck bool) string {
	sc := s.CallerScene()
	if !spaceKnown || sc == "" {
		return ""
	}
	switch sc {
	case wire.MemoryCallerSceneOutward,
		wire.MemoryCallerSceneDevAgentHandoff,
		wire.MemoryCallerSceneLockscreenPush,
		wire.MemoryCallerSceneThirdPartyExt:
		return ""
	}
	projects := s.Projects()
	slices.Sort(projects)
	tiers := s.AuthorizedTiers()
	slices.Sort(tiers)
	topics := slices.Clone(s.confirmedTopics)
	slices.Sort(topics)
	check := "0"
	if memoryCheck {
		check = "1"
	}
	task := "0"
	if s.taskContext {
		task = "1"
	}
	return "role=" + role +
		"|scene=" + string(sc) +
		"|space=" + s.params.Space +
		"|domain=" + s.params.Domain +
		"|rdom=" + s.receiverDomain +
		"|asm=" + s.assembly +
		"|projects=" + strings.Join(projects, ",") +
		"|tiers=" + strings.Join(tiers, ",") +
		"|topics=" + strings.Join(topics, ",") +
		"|task=" + task +
		"|lang=" + lang +
		"|check=" + check
}

// StandingOnly never edits the shared pool, which also serves dynamic recall.
func StandingOnly(entries []Entry) []Entry {
	var out []Entry
	for _, e := range entries {
		if e.IsStanding() {
			out = append(out, e)
		}
	}
	return out
}

func standingText(e proto.AssistantEntry) string {
	return textfmt.OneLine(prompts.ContextBody(e.Text))
}

func standingLine(e proto.AssistantEntry) string {
	return "[" + strings.TrimPrefix(string(e.ID), ExtensionEntryIDPrefix) + "] " + standingText(e)
}

// Standing charges the localized heading and stable row IDs before delivery
// accounting. Skipped rows remain available to dynamic recall.
func Standing(entries []proto.AssistantEntry, lang string, limit int) (string, []proto.AssistantEntry) {
	return StandingWithActiveRecall(entries, lang, limit, memrecall.ActiveRecallEnabled(os.Getenv))
}

// StandingAll renders every selected standing entry without a byte ceiling. The caller applies scene, sensitivity
// and applicability selection first; an over-threshold result is reported separately and still sent in full.
func StandingAll(entries []proto.AssistantEntry, lang string) (string, []proto.AssistantEntry) {
	d := prompts.StandingMemory{Language: lang, ActiveRecall: memrecall.ActiveRecallEnabled(os.Getenv)}
	for _, e := range entries {
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: standingLine(e)})
	}
	return prompts.RenderStandingMemory(d), entries
}

// StandingWithActiveRecall renders standing memory with an explicit active-recall
// toggle so callers and tests share the same budget accounting and template path.
func StandingWithActiveRecall(entries []proto.AssistantEntry, lang string, limit int, activeRecall bool) (string, []proto.AssistantEntry) {
	d := prompts.StandingMemory{Language: lang, Entries: []prompts.MemoryEntry{{Text: "x"}}, ActiveRecall: activeRecall}
	left := limit - len(prompts.RenderStandingMemory(d)) + len("x") + len("\n  - ")
	var kept []proto.AssistantEntry
	for i := len(entries) - 1; i >= 0; i-- {
		cost := len(standingLine(entries[i])) + len("\n  - ")
		if cost <= left {
			kept = append(kept, entries[i])
			left -= cost
		}
	}
	slices.Reverse(kept)
	d.Entries = nil
	for _, e := range kept {
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: standingLine(e)})
	}
	return prompts.RenderStandingMemory(d), kept
}

// Pins remembers the selected text and order, never authorization. Each turn
// must still find an active entry from the same source under current policy.
type Pins struct {
	mu       sync.Mutex
	sessions map[[2]string]*Version
	order    [][2]string
}
type pinned struct {
	id, source, text, domain string
	unverified               bool
}

func (p *Pins) Reset(machine, session string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := [2]string{machine, session}
	delete(p.sessions, key)
	if i := slices.Index(p.order, key); i >= 0 {
		p.order = slices.Delete(p.order, i, i+1)
	}
}

type pinnedState struct {
	fingerprint       [sha256.Size]byte
	pinnedFingerprint [sha256.Size]byte
	rows              []pinned
}

// Version is a checkpointed standing pin. It stays locked while the active
// standing set's content fingerprint is unchanged, and refreshes on the next
// turn whenever standing entries are added, removed, revoked, or edited.
type Version struct {
	checkpoint string
	state      atomic.Pointer[pinnedState]
}

// Open reuses the current version on ordinary turns and recovery retries.
func (p *Pins) Open(machine, session, checkpoint string) *Version {
	if session == "" {
		return &Version{}
	}
	key := [2]string{machine, session}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sessions == nil {
		p.sessions = map[[2]string]*Version{}
	}
	if v := p.sessions[key]; v != nil {
		// A busy conversation can outlive many short-lived sessions.
		i := slices.Index(p.order, key)
		copy(p.order[i:], p.order[i+1:])
		p.order[len(p.order)-1] = key
		if checkpoint == "" || v.checkpoint == checkpoint {
			return v
		}
	} else {
		if len(p.order) >= 1024 {
			delete(p.sessions, p.order[0])
			p.order = p.order[1:]
		}
		p.order = append(p.order, key)
	}
	v := &Version{checkpoint: checkpoint}
	p.sessions[key] = v
	return v
}

// Select applies a previously pinned version when the active standing entries'
// content fingerprint is unchanged. Any standing add, removal, revocation, or
// content edit switches the open conversation to the new entries immediately.
func (v *Version) Select(entries []Entry) []Entry {
	st := v.state.Load()
	if st == nil || standingFingerprint(entries) != st.fingerprint {
		return entries
	}
	version := st.rows
	wanted := make(map[string]int, len(version))
	for i, p := range version {
		wanted[p.id] = i
	}
	current := make([]Entry, len(version))
	for _, e := range entries {
		if i, ok := wanted[e.ID()]; ok && e.IsStanding() {
			current[i] = e
		}
	}
	var out []Entry
	for i, p := range version {
		if e := current[i]; e.record.ID != "" && e.source == p.source && e.domain() == p.domain {
			if p.unverified {
				no := false
				e.record.SpeakerVerified = &no
			}
			e.record.Text, e.record.Standing = p.text, true
			out = append(out, e)
		}
	}
	return out
}

func (version *Version) Remember(entries []Entry, selected []proto.AssistantEntry) {
	cur := version.state.Load()
	if len(entries) == 0 && cur == nil {
		return
	}
	fp := standingFingerprint(entries)
	if cur != nil && (cur.fingerprint == fp || cur.pinnedFingerprint == fp) {
		return
	}
	chosen := map[string]bool{}
	for _, e := range selected {
		chosen[strings.TrimPrefix(string(e.ID), ExtensionEntryIDPrefix)] = true
	}
	var rows []pinned
	var keptEntries []Entry
	for _, e := range entries {
		if chosen[e.ID()] && e.IsStanding() {
			rows = append(rows, pinned{id: e.ID(), source: e.source, text: e.record.Text, domain: e.domain(), unverified: e.record.SpeakerVerified != nil && !*e.record.SpeakerVerified})
			keptEntries = append(keptEntries, e)
		}
	}
	next := &pinnedState{
		fingerprint:       fp,
		pinnedFingerprint: standingFingerprint(keptEntries),
		rows:              rows,
	}
	version.state.CompareAndSwap(cur, next)
}

func standingFingerprint(entries []Entry) [sha256.Size]byte {
	var standing []Entry
	for _, e := range entries {
		if e.IsStanding() {
			standing = append(standing, e)
		}
	}
	slices.SortFunc(standing, func(a, b Entry) int {
		if c := strings.Compare(a.ID(), b.ID()); c != 0 {
			return c
		}
		if c := strings.Compare(a.source, b.source); c != 0 {
			return c
		}
		if c := strings.Compare(a.domain(), b.domain()); c != 0 {
			return c
		}
		return strings.Compare(a.record.Text, b.record.Text)
	})
	h := sha256.New()
	var lenBuf [8]byte
	writeStr := func(s string) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(s))
	}
	writeCount := func(n int) {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(n))
		_, _ = h.Write(lenBuf[:])
	}
	writeCount(len(standing))
	for _, e := range standing {
		writeStr(e.ID())
		writeStr(e.source)
		writeStr(e.domain())
		writeStr(e.record.Text)
		writeStr(e.record.OriginSpace)
		if e.record.SpeakerVerified != nil && !*e.record.SpeakerVerified {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
		writeCount(len(e.record.Categories))
		for _, c := range e.record.Categories {
			writeStr(c)
		}
		writeCount(len(e.record.Subjects))
		for _, s := range e.record.Subjects {
			writeStr(s)
		}
		if e.where != nil {
			writeStr(string(e.where.Mode))
			writeCount(len(e.where.Places))
			for _, p := range e.where.Places {
				writeStr(string(p.Kind))
				writeStr(string(p.ID))
			}
		} else {
			writeStr("")
		}
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum
}
